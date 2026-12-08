package batchimage

import (
	"context"
	"errors"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// D-IMG-P1-1 的回归：批量生图的选渠与 /models 列表必须与调用者的**方案上下文**取交集，
// 防止受限 Key（被管理员钉在某一档上）把活派到档外渠道（那是别人付钱的额度）。
//
// 夹具刻意让档外渠道更"该被选中"（延迟 0、id 更小）：不设边界时按延迟选，一定选它。
// 两个方向都要守：① 有方案语义时档外渠道一个都不许选；② 真正无方案的存量 Key 仍按全站选。

const (
	track4PlanModel  = "track4-batch-image-model"
	track4OtherModel = "track4-batch-image-other"
)

// track4PlanFixture 是一个启用中的方案 + 一把显式绑定它的 Key + 主人对它的授权。
type track4PlanFixture struct {
	planID int
	key    model.APIKey
	userID int
}

// track4Enforced 是「这次请求处在方案语义里」的上下文（handler 对受限 Key / 点名方案 /
// 方案过滤上下文的统一表达）。
func track4Enforced(plan *model.AccessPlan) PlanContext {
	return PlanContext{Plan: plan, Required: true}
}

// setupTrack4PlanDB 起内存库并把 op 层缓存全部刷一遍（方案 / 渠道 / API Key 都靠它）。
func setupTrack4PlanDB(t *testing.T) context.Context {
	t.Helper()
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	return ctx
}

// seedTrack4Plan 建方案、主人授权、Key 与 Key 的方案绑定，全部走生产写入口。
//
// 三件事缺一不可：Key 自己绑定（api_key_access_plans）、主人当前仍被授予、方案启用。
// 少任何一件都不代表「这把 Key 不限档」——受限 Key 的档不可用时必须 fail closed。
func seedTrack4Plan(t *testing.T, ctx context.Context, slug string) track4PlanFixture {
	t.Helper()
	user, err := op.UserCreate(model.UserCreateRequest{
		Username: "track4-plan-user-" + slug,
		Password: "test-password-123",
		Role:     model.UserRoleUser,
		Status:   model.UserStatusActive,
		Balance:  50,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	plan := model.AccessPlan{Slug: slug, DisplayName: slug, Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan %s: %v", slug, err)
	}
	if err := op.UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to user: %v", err)
	}
	key := model.APIKey{UserID: user.ID, Name: "track4-" + slug, APIKey: "sk-moxia-track4-" + slug, Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to key: %v", err)
	}
	return track4PlanFixture{planID: plan.ID, key: key, userID: user.ID}
}

// seedTrack4BatchChannel 建一个承接批处理的 Gemini 渠道；delay 越小越"该被选中"。
func seedTrack4BatchChannel(t *testing.T, ctx context.Context, name, modelName string, delay int) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Name:           name,
		Type:           outbound.OutboundTypeGemini,
		Enabled:        true,
		SelectedModels: []string{modelName},
		BaseUrls:       []model.BaseUrl{{URL: "https://" + name + ".track4.invalid", Delay: delay}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-" + name}},
		BatchImage: &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   []string{modelName},
		},
	}
	if err := op.ChannelCreate(channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	// 渠道缓存是进程级的：不收拾就会漏到本包后续用例里（它们各自起库，但不会重刷缓存）。
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, context.Background()) })
	return channel
}

// seedTrack4PlainChannel 建一个**不承接批处理**的普通渠道（方案目标可以指向它，
// 但它永远不会成为批处理候选——用来构造"档内有规则但没有批处理候选"这种形状）。
func seedTrack4PlainChannel(t *testing.T, ctx context.Context, name string, modelNames ...string) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Name:           name,
		Type:           outbound.OutboundTypeOpenAIChat,
		Enabled:        true,
		SelectedModels: modelNames,
		BaseUrls:       []model.BaseUrl{{URL: "https://" + name + ".track4.invalid"}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-" + name}},
	}
	if err := op.ChannelCreate(channel, ctx); err != nil {
		t.Fatalf("create plain channel %s: %v", name, err)
	}
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, context.Background()) })
	return channel
}

// bindTrack4Routes 整表保存这个方案的路由目标，返回刷新后的方案快照。
//
// 必须一次传全：AccessPlanUpdateRouteTargets 是**整表替换**，分两次调会把前一次的规则删掉。
func bindTrack4Routes(t *testing.T, ctx context.Context, fixture track4PlanFixture, targets ...model.AccessRouteTarget) *model.AccessPlan {
	t.Helper()
	for index := range targets {
		targets[index].AccessPlanID = fixture.planID
		targets[index].Priority = 1
		targets[index].Weight = 1
		targets[index].Enabled = true
	}
	plan, err := op.AccessPlanUpdateRouteTargets(fixture.planID, targets, ctx)
	if err != nil {
		t.Fatalf("bind route targets into plan %d: %v", fixture.planID, err)
	}
	return &plan
}

// bindTrack4Route 给方案这个模型挂一条目标渠道。
func bindTrack4Route(t *testing.T, ctx context.Context, fixture track4PlanFixture, modelName string, channelID int) *model.AccessPlan {
	t.Helper()
	return bindTrack4Routes(t, ctx, fixture, model.AccessRouteTarget{
		RequestModel:  modelName,
		ChannelID:     channelID,
		UpstreamModel: modelName,
	})
}

// loadTrack4Plan 读一份带 RouteProfile / MemberChannelIDs 的方案快照（与 handler 拿到的同源）。
func loadTrack4Plan(t *testing.T, ctx context.Context, planID int) *model.AccessPlan {
	t.Helper()
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list plans: %v", err)
	}
	for index := range plans {
		if plans[index].ID != planID {
			continue
		}
		plan := plans[index]
		return &plan
	}
	t.Fatalf("plan %d is not in the cache", planID)
	return nil
}

// 档内配了目标渠道：选渠只能在目标渠道里选，档外那个"更快"的渠道一次都不许被选中。
func TestSelectChannelInPlanKeepsCandidatesInsidePlanTargets(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-targets")
	outside := seedTrack4BatchChannel(t, ctx, "track4-targets-outside", track4PlanModel, 0)
	inside := seedTrack4BatchChannel(t, ctx, "track4-targets-inside", track4PlanModel, 7)
	plan := bindTrack4Route(t, ctx, fixture, track4PlanModel, inside.ID)

	// 对照：没有任何方案语义时选的是档外那个（存量全站口径）。
	unscoped, err := SelectChannelInPlan(ctx, PlanContext{}, track4PlanModel)
	if err != nil {
		t.Fatalf("unscoped select: %v", err)
	}
	if unscoped.Channel.ID != outside.ID {
		t.Fatalf("unscoped select picked channel %d, want the faster out-of-plan channel %d (fixture sanity)",
			unscoped.Channel.ID, outside.ID)
	}

	scoped, err := SelectChannelInPlan(ctx, track4Enforced(plan), track4PlanModel)
	if err != nil {
		t.Fatalf("scoped select: %v", err)
	}
	if scoped.Channel.ID != inside.ID {
		t.Fatalf("scoped select picked channel %d, want the in-plan channel %d", scoped.Channel.ID, inside.ID)
	}
}

// 档内没有这个模型的规则时，退回「渠道成员关系」：成员之外的渠道同样不许选。
func TestSelectChannelInPlanFallsBackToPlanMembers(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-members")
	seedTrack4BatchChannel(t, ctx, "track4-members-outside", track4PlanModel, 0)
	inside := seedTrack4BatchChannel(t, ctx, "track4-members-inside", track4PlanModel, 5)
	if _, err := op.ChannelUpdateAccessPlans(inside.ID, []int{fixture.planID}, ctx); err != nil {
		t.Fatalf("bind channel member: %v", err)
	}
	plan := loadTrack4Plan(t, ctx, fixture.planID)
	if len(plan.MemberChannelIDs) != 1 || plan.MemberChannelIDs[0] != inside.ID {
		t.Fatalf("member snapshot = %v, want [%d] (fixture must exercise the member fallback)", plan.MemberChannelIDs, inside.ID)
	}

	scoped, err := SelectChannelInPlan(ctx, track4Enforced(plan), track4PlanModel)
	if err != nil {
		t.Fatalf("scoped select: %v", err)
	}
	if scoped.Channel.ID != inside.ID {
		t.Fatalf("scoped select picked channel %d, want the member channel %d", scoped.Channel.ID, inside.ID)
	}
}

// 模型目标与成员渠道同时存在时取交集：目标里有、但这一档没把它勾成成员的渠道不许选。
func TestSelectChannelInPlanIntersectsTargetsWithMembers(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-intersect")
	outside := seedTrack4BatchChannel(t, ctx, "track4-intersect-outside", track4PlanModel, 0)
	inside := seedTrack4BatchChannel(t, ctx, "track4-intersect-inside", track4PlanModel, 6)
	// 目标表里两条渠道都在（整表保存会把目标渠道并进成员表），随后把成员表收窄回 inside：
	// 只有既被这一档授为成员、又被这个模型的目标点名的渠道才合法。
	bindTrack4Routes(t, ctx, fixture,
		model.AccessRouteTarget{RequestModel: track4PlanModel, ChannelID: outside.ID, UpstreamModel: track4PlanModel},
		model.AccessRouteTarget{RequestModel: track4PlanModel, ChannelID: inside.ID, UpstreamModel: track4PlanModel},
	)
	if err := op.AccessPlanMemberChannelsSet(fixture.planID, []int{inside.ID}, ctx); err != nil {
		t.Fatalf("set plan members: %v", err)
	}
	// 成员写入入口只动成员表、不重建方案缓存：刷一次缓存再读，才对得上生产里 handler 拿到的快照。
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	plan := loadTrack4Plan(t, ctx, fixture.planID)
	if len(plan.MemberChannelIDs) != 1 || plan.MemberChannelIDs[0] != inside.ID {
		t.Fatalf("member snapshot = %v, want [%d]", plan.MemberChannelIDs, inside.ID)
	}

	scoped, err := SelectChannelInPlan(ctx, track4Enforced(plan), track4PlanModel)
	if err != nil {
		t.Fatalf("scoped select: %v", err)
	}
	if scoped.Channel.ID != inside.ID {
		t.Fatalf("scoped select picked channel %d, want the intersection channel %d (out-of-plan %d must never be pinned)",
			scoped.Channel.ID, inside.ID, outside.ID)
	}

	// 反向：成员只剩一条不承接批处理的渠道时，交集为空 → 一个候选都没有。
	fixtureNoBatch := seedTrack4Plan(t, ctx, "track4-intersect-empty")
	plain := seedTrack4PlainChannel(t, ctx, "track4-intersect-plain", track4PlanModel)
	bindTrack4Routes(t, ctx, fixtureNoBatch,
		model.AccessRouteTarget{RequestModel: track4PlanModel, ChannelID: inside.ID, UpstreamModel: track4PlanModel},
	)
	if err := op.AccessPlanMemberChannelsSet(fixtureNoBatch.planID, []int{plain.ID}, ctx); err != nil {
		t.Fatalf("set plan members: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	emptyPlan := loadTrack4Plan(t, ctx, fixtureNoBatch.planID)
	if _, err := SelectChannelInPlan(ctx, track4Enforced(emptyPlan), track4PlanModel); !errors.Is(err, ErrModelOutsidePlan) {
		t.Fatalf("error = %v, want ErrModelOutsidePlan (target ∩ members is empty)", err)
	}
}

// 档内认得这个模型、但目标渠道不是批处理渠道：一个合法候选都没有，如实拒绝，绝不回落。
func TestSelectChannelInPlanBlocksWhenPlanHasNoBatchCandidate(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-blocked")
	seedTrack4BatchChannel(t, ctx, "track4-blocked-outside", track4PlanModel, 0)
	plain := seedTrack4PlainChannel(t, ctx, "track4-blocked-plain", track4PlanModel)
	plan := bindTrack4Route(t, ctx, fixture, track4PlanModel, plain.ID)

	if _, err := SelectChannelInPlan(ctx, track4Enforced(plan), track4PlanModel); !errors.Is(err, ErrModelOutsidePlan) {
		t.Fatalf("error = %v, want ErrModelOutsidePlan (the plan has no batch-capable target)", err)
	}
}

// 受限 Key 的档里既没有这个模型的规则、也没勾成员：零合法目标 = 全拒，不许回落到全站。
func TestSelectChannelInPlanDeniesPlanWithNoTargetsOrMembers(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-empty-plan")
	seedTrack4BatchChannel(t, ctx, "track4-empty-plan-outside", track4PlanModel, 0)
	plan := loadTrack4Plan(t, ctx, fixture.planID)
	if len(plan.MemberChannelIDs) != 0 {
		t.Fatalf("fixture plan must start without members, got %v", plan.MemberChannelIDs)
	}

	if _, err := SelectChannelInPlan(ctx, track4Enforced(plan), track4PlanModel); !errors.Is(err, ErrModelOutsidePlan) {
		t.Fatalf("error = %v, want ErrModelOutsidePlan (an empty plan authorizes nothing)", err)
	}
	// 列表侧同口径：同一份上下文给不出一张"全站可用"清单。
	offers, err := AvailableModels(ctx, track4Enforced(plan))
	if err != nil {
		t.Fatalf("available models: %v", err)
	}
	if len(offers) != 0 {
		t.Fatalf("models for an empty plan = %v, want none", offers)
	}
}

// 处在方案语义里却拿不到档（方案头不存在 / 档被停用 / 鉴权出口解析失败）：必须本地拒绝。
func TestPlanRequiredWithoutPlanFailsClosed(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	seedTrack4BatchChannel(t, ctx, "track4-unavailable", track4PlanModel, 0)
	ownerID := seedBatchImageUser(t, ctx, 10)

	if _, err := SelectChannelInPlan(ctx, PlanContext{Required: true}, track4PlanModel); !errors.Is(err, ErrPlanUnavailable) {
		t.Fatalf("select error = %v, want ErrPlanUnavailable", err)
	}
	if _, err := AvailableModels(ctx, PlanContext{Required: true}); !errors.Is(err, ErrPlanUnavailable) {
		t.Fatalf("models error = %v, want ErrPlanUnavailable", err)
	}

	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: DefaultResolver(),
	}
	_, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  ownerID,
		OwnerTokenID: 1,
		Model:        track4PlanModel,
		PlanRequired: true,
		Items:        []SubmitItem{{CustomID: "a", Prompt: "a plan-required prompt"}},
	})
	if !errors.Is(err, ErrPlanUnavailable) {
		t.Fatalf("submit error = %v, want ErrPlanUnavailable", err)
	}
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Count(&jobs).Error; err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("a plan-unavailable submit created %d jobs, want 0", jobs)
	}
}

// 真正无方案（Key 没有绑定、也没点名方案）：保持存量的全站选渠，不被新边界收紧。
func TestSelectChannelInPlanKeepsLegacyNoPlanOpen(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fast := seedTrack4BatchChannel(t, ctx, "track4-open-fast", track4PlanModel, 0)
	seedTrack4BatchChannel(t, ctx, "track4-open-slow", track4PlanModel, 9)

	selection, err := SelectChannelInPlan(ctx, PlanContext{}, track4PlanModel)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if selection.Channel.ID != fast.ID {
		t.Fatalf("select picked channel %d, want %d: no plan context must not narrow", selection.Channel.ID, fast.ID)
	}
	// 兜底推导出来的档（Required=false）同样不收窄：它不是管理员给这把 Key 的范围。
	derived := &model.AccessPlan{ID: 424242, Slug: "derived", Enabled: true}
	if _, err := SelectChannelInPlan(ctx, PlanContext{Plan: derived}, track4PlanModel); err != nil {
		t.Fatalf("a derived plan without a plan context must stay unscoped: %v", err)
	}
}

// 提交路径必须真的用上档边界（不是只在选渠函数里生效）。
func TestSubmitStaysInsideThePlanBoundary(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-submit")
	outside := seedTrack4BatchChannel(t, ctx, "track4-submit-outside", track4PlanModel, 0)
	inside := seedTrack4BatchChannel(t, ctx, "track4-submit-inside", track4PlanModel, 6)
	plan := bindTrack4Route(t, ctx, fixture, track4PlanModel, inside.ID)

	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: DefaultResolver(),
	}
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  fixture.userID,
		OwnerTokenID: fixture.key.ID,
		Model:        track4PlanModel,
		AccessPlan:   plan,
		PlanRequired: true,
		Items:        []SubmitItem{{CustomID: "a", Prompt: "a track4 plan boundary prompt"}},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if job.ChannelID != inside.ID {
		t.Fatalf("job channel = %d, want the in-plan channel %d (out-of-plan %d must never be pinned)",
			job.ChannelID, inside.ID, outside.ID)
	}
}

// /models 列表与选渠同一套判据：档外渠道承接的模型不许出现在列表里。
func TestAvailableModelsFollowsThePlanBoundary(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	fixture := seedTrack4Plan(t, ctx, "track4-models")
	inside := seedTrack4BatchChannel(t, ctx, "track4-models-inside", track4PlanModel, 0)
	seedTrack4BatchChannel(t, ctx, "track4-models-outside", track4OtherModel, 0)
	plan := bindTrack4Route(t, ctx, fixture, track4PlanModel, inside.ID)

	offers, err := AvailableModels(ctx, track4Enforced(plan))
	if err != nil {
		t.Fatalf("available models: %v", err)
	}
	listed := make(map[string][]string, len(offers))
	for _, offer := range offers {
		listed[offer.Model] = offer.Providers
	}
	if _, ok := listed[track4OtherModel]; ok {
		t.Fatalf("out-of-plan model %q was listed: %v (that publishes an unauthorized candidate)", track4OtherModel, offers)
	}
	providers, ok := listed[track4PlanModel]
	if !ok || len(providers) != 1 || providers[0] != model.BatchImageProviderGeminiAPI {
		t.Fatalf("in-plan model %q = %v, want [%s]", track4PlanModel, providers, model.BatchImageProviderGeminiAPI)
	}

	// 无方案上下文（内部直调 / 存量 Key）仍看到全部：这是存量口径，不冒充"收窄过"。
	open, err := AvailableModels(ctx, PlanContext{})
	if err != nil {
		t.Fatalf("available models without a plan: %v", err)
	}
	if len(open) != 2 {
		t.Fatalf("models without a plan = %v, want both fixtures", open)
	}
}

// 输出单位：一条子项一张图。多图请求在**受理**这一步就拒，绝不先按多张预扣再只交一张。
func TestSubmitRejectsMoreThanOneImagePerItem(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	seedTrack4BatchChannel(t, ctx, "track4-output-unit", track4PlanModel, 0)
	ownerID := seedBatchImageUser(t, ctx, 10)
	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: DefaultResolver(),
	}
	submit := func(outputCount int) (*model.BatchImageJob, error) {
		return service.Submit(ctx, SubmitInput{
			OwnerUserID:  ownerID,
			OwnerTokenID: 1,
			Model:        track4PlanModel,
			Items: []SubmitItem{{
				CustomID:    "unit",
				Prompt:      "one image per item",
				OutputCount: outputCount,
			}},
		})
	}

	if _, err := submit(2); !errors.Is(err, ErrUnsupportedOutputCount) {
		t.Fatalf("submit with output_count=2: err = %v, want ErrUnsupportedOutputCount", err)
	}
	// 0 是"不指定、由上游默认"的存量写法，1 是显式单位：两者都按一张预扣与结算。
	for _, outputCount := range []int{0, 1} {
		job, err := submit(outputCount)
		if err != nil {
			t.Fatalf("submit with output_count=%d: %v", outputCount, err)
		}
		if job.ItemCount != 1 || job.HoldAmount != 0 {
			t.Fatalf("output_count=%d: item_count=%d hold=%v, want one item and no hold at unit price 0",
				outputCount, job.ItemCount, job.HoldAmount)
		}
	}
}

// 预扣按**条数**算（不是按每条的 output_count 求和）：历史任务行带 >1 的旧值也不再多冻钱。
func TestCountOutputsReservesOneImagePerItem(t *testing.T) {
	items := []SubmitItem{{OutputCount: 0}, {OutputCount: 1}, {OutputCount: 3}}
	if got := countOutputs(items); got != len(items) {
		t.Fatalf("countOutputs = %d, want %d (one image per item is the billing unit)", got, len(items))
	}
}

// 判定点：Key 有绑定行时 AccessPlanExplicitlyHeldByKey=false 是**否决**，不是退回全站的理由。
//
// 对应两条真实绕过：① 主人被降档/撤权后，旧绑定行还在，以前会拿旧档继续选路与计价；
// ② 绑定指向的档已被删（悬空行），严格解析报错→nil，以前会当成「无方案」退回全站。
func TestDecidePlanContextTreatsHeldAsVetoForBoundKeys(t *testing.T) {
	plan := &model.AccessPlan{ID: 7, Slug: "vip", Enabled: true}
	cases := []struct {
		name     string
		facts    PlanFacts
		wantErr  bool
		wantReq  bool
		wantPlan int
	}{
		{
			name:    "bound key whose owner lost the grant is vetoed",
			facts:   PlanFacts{Plan: plan, KeyBound: true, Held: false},
			wantErr: true,
		},
		{
			name:    "bound key with a dangling binding has no plan",
			facts:   PlanFacts{Plan: nil, KeyBound: true, Held: false},
			wantErr: true,
		},
		{
			name:    "bound key whose filter resolution failed is vetoed",
			facts:   PlanFacts{Plan: plan, Resolved: true, PlanErr: errors.New("fixture resolution failure"), KeyBound: true, Held: true},
			wantErr: true,
		},
		{
			name:     "bound key that still holds the plan is allowed",
			facts:    PlanFacts{Plan: plan, KeyBound: true, Held: true},
			wantReq:  true,
			wantPlan: plan.ID,
		},
		{
			name:     "unbound key naming a plan is narrowed to it",
			facts:    PlanFacts{Plan: plan, Named: true},
			wantReq:  true,
			wantPlan: plan.ID,
		},
		{
			name:    "unbound key naming an unresolvable plan fails closed",
			facts:   PlanFacts{Plan: nil, Named: true},
			wantErr: true,
		},
		{
			name:     "filter resolution alone is enough to enforce",
			facts:    PlanFacts{Plan: plan, Resolved: true},
			wantReq:  true,
			wantPlan: plan.ID,
		},
		{
			name:  "genuinely no-plan key stays open",
			facts: PlanFacts{Plan: plan},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecidePlanContext(tc.facts)
			if tc.wantErr {
				if !errors.Is(err, ErrPlanUnavailable) {
					t.Fatalf("error = %v, want ErrPlanUnavailable", err)
				}
				if got.Required {
					t.Fatalf("a vetoed plan context must not be marked Required: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Required != tc.wantReq {
				t.Fatalf("Required = %v, want %v", got.Required, tc.wantReq)
			}
			if tc.wantPlan != 0 && (got.Plan == nil || got.Plan.ID != tc.wantPlan) {
				t.Fatalf("plan = %+v, want id %d", got.Plan, tc.wantPlan)
			}
		})
	}
}

// KeyHasPlanBindings 必须按**绑定行**算，不能看 APIKey.AccessPlanIDs 投影：
// 投影会跳过「档已不在缓存里」的绑定， dangling 绑定于是被误判成无方案 Key。
func TestKeyHasPlanBindingsSeesDanglingRows(t *testing.T) {
	ctx := setupTrack4PlanDB(t)
	ownerID := seedBatchImageUser(t, ctx, 10)
	key := model.APIKey{UserID: ownerID, Name: "track4-dangling-key", APIKey: "sk-moxia-track4-dangling-key", Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if bound, err := KeyHasPlanBindings(ctx, key.ID); err != nil || bound {
		t.Fatalf("fresh unbound key: bound=%v err=%v, want false/nil", bound, err)
	}

	// 悬空绑定：绑定行指向一个根本不存在的档（FK 未开，历史数据里确实可能出现）。
	if err := db.GetDB().WithContext(ctx).Create(&model.APIKeyAccessPlan{
		APIKeyID: key.ID, AccessPlanID: 999999, IsDefault: true,
	}).Error; err != nil {
		t.Fatalf("insert dangling binding: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh cache: %v", err)
	}
	projected, err := op.APIKeyGet(key.ID, ctx)
	if err != nil {
		t.Fatalf("load api key: %v", err)
	}
	if len(projected.AccessPlanIDs) != 0 {
		t.Fatalf("fixture sanity: the projection must hide the dangling plan, got %v", projected.AccessPlanIDs)
	}
	if bound, err := KeyHasPlanBindings(ctx, key.ID); err != nil || !bound {
		t.Fatalf("dangling binding: bound=%v err=%v, want true/nil (projection says otherwise)", bound, err)
	}
}
