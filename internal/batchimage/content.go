package batchimage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// 取图。
//
// 【为什么不把图片存下来】上游的结果文件本身就是唯一真源：它由上游托管、按自己的
// 保留期清理、多副本、可流式读。我们再存一份的代价是：一份 GB 级的存储、一套
// 一致性对账、还要回答"上游删了我这份留不留"这种没人想管的问题。
//
// 【所以取图的动作是】重新打开上游结果流，扫到对应的那一行，把那几张图的字节
// 直接转发给客户端。见 model.BatchImageItem 的注释：我们只存"它在上游的哪一行"。
//
// 【代价必须说清楚】每次取图都要重读结果流的前缀。一批 200 条、单条 4K 图的话，
// 取最后一条要读掉前面全部内容。这是刻意的取舍——本功能的使用方式是"跑完一次性
// 打包下载"，而不是"反复单张预览"。真要优化首图延迟，正确的做法是让上游提供按行
// 的 byte range，而不是我们自己存一份。

// ErrItemImageNotFound 表示结果流里没有这个子项的图。
var ErrItemImageNotFound = errors.New("batch image: no image for this item")

// ContentResolver 把一条任务解析成可用的 provider 与渠道。
//
// 抽成函数是为了让 handler 层不直接碰 ProviderFor / 密钥解析，
// 也让这条路径能在测试里用一个假上游跑通。
type ContentResolver func(ctx context.Context, job *model.BatchImageJob) (Provider, ChannelContext, error)

// DefaultContentResolver 用包级默认解析器（生产用）。
func DefaultContentResolver(ctx context.Context, job *model.BatchImageJob) (Provider, ChannelContext, error) {
	if job == nil {
		return nil, ChannelContext{}, fmt.Errorf("batch image: nil job")
	}
	if defaultResolver == nil {
		return nil, ChannelContext{}, fmt.Errorf("batch image: no channel resolver configured")
	}
	channel, channelKey, err := defaultResolver.Resolve(ctx, job.ChannelID, job.ChannelKeyID)
	if err != nil {
		return nil, ChannelContext{}, err
	}
	provider, err := ProviderFor(channel)
	if err != nil {
		return nil, ChannelContext{}, err
	}
	return provider, channelContextOf(channel, channelKey), nil
}

// —— U5：渠道闸门票 ——
//
// 口径见 internal/relay/balancer/channel_gate.go 与任务书 §2：**每一次真实上游操作**
// 认一张票（并发位 + RPM 名额 + TPM 估算输入），票在字节出门前封口。
//
// 取图这条路径上的操作单位是「打开一次结果流」。它内部可能发好几次 HTTP
// （Gemini 先查文件元数据再下载；Vertex 先换 token、列前缀，再逐个分片下载），
// 但对外仍是一次结果读取，只占一张票：把内部跳数拆成多张票，会让一次下载把渠道的
// 并发位和 RPM 名额吃掉好几份，等于我们自己把渠道打成限流。
//
// 【这唯一的一张票认在 provider】Submit/Poll/Cancel 各自在出门前 AdmitOperation；
// OpenResult 把那一张票挂到返回的读取器上（Vertex 的换 token、列前缀、逐分片下载
// 全算在这一张票里），读取器 Close 时统一归还。票必须活到读完：提前归还等于让同
// 渠道的下一次操作在「我们还在读」时挤进来，并发位就形同虚设；漏归还则会把渠道
// 永久占死。worker 与 handler 都会直接调 provider，票认在 provider 才既不漏认、
// 也不重认。
//
// 【本文件只「检票」，不占名额】下面 AcquireChannelTicket 是零等待的可用性探测：
//   - 旧写法在这里也占一张票、再由 provider 占第二张。并发位=1 的渠道上第二张必然
//     被第一张自己挡住（channel_concurrency_limit），取图与撤单会自我卡死——
//     Vertex 多分片读取就是这样红的：第一张票还没还，换 token/列前缀那一跳就撞上了；
//     没撞上并发位时，一次操作还会吃掉渠道两份 RPM 名额。
//   - 检票的价值是「闸满就别去开上游连接」：拒绝时真实出站为 0，调用方按忙处理
//     （留待下一轮 / 回 429），与 provider 侧原子准入给出的 ErrChannelGateBusy 同口径。

// ErrChannelGateBusy 的唯一声明在 provider.go（slice 1），本文件共用。

// channelGateLimits 取这次操作要用的渠道硬限（并发／RPM／TPM，<=0 表示该维度不限）。
//
// 渠道行走 op.ChannelGet（内存缓存，不额外打库）。取不到就按「不限」处理：真正的
// 失败会发生在 provider 那段（它要 BaseURL 与密钥），不该在这里造一个假的限流。
func channelGateLimits(ctx context.Context, channel ChannelContext) (maxConcurrent, rpmLimit, tpmLimit int) {
	if channel.ChannelID <= 0 {
		return 0, 0, 0
	}
	row, err := op.ChannelGet(channel.ChannelID, ctx)
	if err != nil || row == nil {
		return 0, 0, 0
	}
	return row.MaxConcurrent, row.RPMLimit, row.TPMLimit
}

// AcquireChannelTicket 零等待**检票**：只回答「这个渠道这一拍能不能发」，不占名额。
//
// 返回的是一张**空票**：Seal/Release 都是空操作（幂等、nil 安全），调用方习惯性的
// `defer ticket.Release()` 既不会多占也不会多还。真正那一张票由 provider 在字节出门
// 前认（见上面 U5 口径）——票只有认在真正发请求的那一层，一次操作才恰好一张。
//
// 两条口径：
//   - 控制类操作（读结果、撤单）的模型输入是 0——我们不往模型送任何 token，
//     所以 TPM 维度只会被同渠道别的操作已经记下的量挡住；
//   - 零等待：客户端的下载/取消请求不排队，没空位就如实报忙。后台推进同理
//     （任务书「worker 零等待准入」）。
//
// 探测与真正的准入之间可能有别的请求插进来，所以检票通过不等于占到了票：provider
// 侧那一次原子准入才是判决点（它拒绝时同样返回 ErrChannelGateBusy，调用方口径不变）。
// 因此本函数只会有两种结果：闸有空位返回空票，闸满了返回 ErrChannelGateBusy。
func AcquireChannelTicket(ctx context.Context, channel ChannelContext) (*balancer.GateAdmission, error) {
	// 检票是**只读**的：不动并发位、不记 RPM/TPM，所以并发取图的请求不会互相挤掉，
	// 也不会因为一次探测就让真正要出门的那张票占不到名额。
	maxConcurrent, rpmLimit, tpmLimit := channelGateLimits(ctx, channel)
	if !balancer.ChannelGateHasRoom(channel.ChannelID, maxConcurrent, rpmLimit, tpmLimit) {
		return nil, fmt.Errorf("%w: channel gate is at its limit", ErrChannelGateBusy)
	}
	return &balancer.GateAdmission{}, nil
}

// OpenItemImage 打开某个子项的图片字节流。
//
// 返回的 ReadCloser 由调用方负责关闭。mimeType 取自结果里声明的类型。
func OpenItemImage(ctx context.Context, resolve ContentResolver, job *model.BatchImageJob, item *model.BatchImageItem) (io.ReadCloser, string, error) {
	return OpenItemArtifact(ctx, resolve, job, item, 0)
}

// OpenItemArtifact uses a zero-based index within the owned, matched result row.
func OpenItemArtifact(ctx context.Context, resolve ContentResolver, job *model.BatchImageJob, item *model.BatchImageItem, index int) (io.ReadCloser, string, error) {
	if index < 0 {
		return nil, "", ErrItemImageNotFound
	}
	if job == nil || item == nil {
		return nil, "", fmt.Errorf("batch image: open item image with nil job or item")
	}
	if resolve == nil {
		resolve = DefaultContentResolver
	}
	provider, channelCtx, err := resolve(ctx, job)
	if err != nil {
		return nil, "", err
	}

	// U5：打开结果是一次真实上游操作（可能是元数据查询 + 下载两次 HTTP），只认一张票。
	// 这里先检票（闸满就如实报忙、不开上游连接）；票由 provider.OpenResult 认并挂在
	// 返回的读取器上，下面的 defer Close 就是统一归还点（读完、解析失败、找不到都走它）。
	if _, err := AcquireChannelTicket(ctx, channelCtx); err != nil {
		return nil, "", err
	}
	reader, err := provider.OpenResult(ctx, ResultRequest{
		Channel:   channelCtx,
		BatchID:   job.BatchID,
		Model:     job.Model,
		OutputRef: job.ProviderOutputRef,
	})
	if err != nil {
		// provider 自己已经把那张票退干净（未出门全退、出门了留下 RPM 名额），不劳这里。
		return nil, "", err
	}
	// 关掉上游流：图只在下面这一小段里被读进内存，读完就没有继续持有连接的理由。
	// 这一处 Close 同时是票的归还点（票在 provider 的读取器里）。
	defer reader.Close()

	// 边读边找，找到就停。图片字节落在一个有界的单行里（见 maxResultLineBytes）。
	//
	// Select the requested validated artifact within this owned result row.
	var (
		image    ResultImage
		mimeType string
		found    bool
	)
	parseErr := ParseResults(reader, func(lineNumber int, result ParsedResult) error {
		if found {
			return errStopResultScan
		}
		// 匹配规则（两条结果流路径共用同一套，见 matchResultToItem）：
		//   有 key → 必须精确相等，key 是唯一可信的对应关系；
		//   无 key → 用提交时记下的物理行号定位。
		//
		// 🔴 以前这里是"key 为空就认下来"，无 key 的结果流里第一张图会顶替所有人：
		// 下载 B 会拿到 A 的图。行号兜底至少是确定的、与 manifest 一致的。
		if !matchResultToItem(lineNumber, result, *item) {
			return nil
		}
		if index >= len(result.Images) {
			return nil
		}
		image = result.Images[index]
		mimeType = image.MimeType
		found = true
		return errStopResultScan
	})
	if parseErr != nil && !found {
		return nil, "", parseErr
	}
	if !found {
		return nil, "", ErrItemImageNotFound
	}
	if mimeType == "" {
		mimeType = "image/png"
	}
	return io.NopCloser(bytes.NewReader(image.Data)), mimeType, nil
}

// ItemImage 是打包下载时的一项。
type ItemImage struct {
	ItemID        string
	ArtifactIndex int
	Role          string
	CustomID      string
	MimeType      string
	Data          []byte
}

// StreamAllImages 按上游顺序交付每个成功子项的所有非 thought 产物。
//
// 【为什么用回调而不是返回切片】一批 1000 张 4K 图是 GB 级的。
// 攒齐再交给调用方等于把整批读进内存；回调让调用方可以逐张写进 zip 就扔掉。
//
// 某个子项没有图不算错误，那个子项会被跳过（调用方从 onImage 未被调用即可知道）。
// onImage 返回的错误会**立即中断**整个流并原样返回——客户端断开时必须马上停，
// 否则我们会把剩下几百 MB 从上游一路读进内存再丢弃。
func StreamAllImages(ctx context.Context, resolve ContentResolver, job *model.BatchImageJob, items []model.BatchImageItem, onImage func(ItemImage) error) error {
	if job == nil {
		return fmt.Errorf("batch image: stream images with nil job")
	}
	if resolve == nil {
		resolve = DefaultContentResolver
	}
	if len(items) == 0 {
		return nil
	}

	// wanted = 需要出图的（成功的那些）；order = **全部**条目按提交顺序。
	//
	// 【为什么 order 必须是全部而不是只成功的】ParseResults 给的 lineNumber 是
	// 结果流里的**物理行号**，而结果流是按提交顺序一行一条（含失败行）。若 order
	// 只装成功的条目，第 5 行（成功）会被映射成 order[4]，也就是"第 5 个成功的条目"
	// 而不是"第 5 个条目"—— 一旦前面有失败行，图就挂到别人名下了。
	// worker.go 的 indexOne 用的是全量 items，这里必须同口径。
	wanted := make(map[string]model.BatchImageItem, len(items))
	reserved := map[string]bool{}
	order := make([]string, 0, len(items))
	for _, item := range items {
		order = append(order, item.CustomID)
		reserved[strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return '_'
		}, item.CustomID)] = true
		if item.Status != model.BatchImageItemStatusSuccess {
			continue
		}
		wanted[item.CustomID] = item
	}
	if len(wanted) == 0 {
		return nil
	}

	provider, channelCtx, err := resolve(ctx, job)
	if err != nil {
		return err
	}
	// U5：打包下载是流式的，票必须活到读取器 Close —— 读完之前提前归还等于把
	// 并发位让给同渠道的下一次操作，而我们的上游连接还开着。票由 provider.OpenResult
	// 认（一次多分片读取 = 一张票），挂在那张读取器上，下面的 defer Close 统一归还。
	if _, err := AcquireChannelTicket(ctx, channelCtx); err != nil {
		return err
	}
	reader, err := provider.OpenResult(ctx, ResultRequest{
		Channel:   channelCtx,
		BatchID:   job.BatchID,
		Model:     job.Model,
		OutputRef: job.ProviderOutputRef,
	})
	if err != nil {
		// provider 已经自己退票（未出门全退）。
		return err
	}
	defer reader.Close()

	// 回调错误用**局部**变量捕获（不能是包级变量：并发打包的多个请求会互相覆盖，
	// 那会让 A 的客户端断开导致 B 的响应被判定为失败）。
	var sendErr error
	emitted := make(map[string]bool, len(wanted))

	// 上游可能乱序（见 worker.go 里 indexOne 的注释），所以按 key 匹配而不是按出现顺序。
	parseErr := ParseResults(reader, func(lineNumber int, result ParsedResult) error {
		if sendErr != nil {
			// 客户端已经断了：继续读只会把剩余上游流白白下进内存再丢弃。
			return errStopResultScan
		}
		if len(result.Images) == 0 {
			return nil
		}
		// 与单图取图共用同一套匹配规则（key 优先、无 key 用行号兜底）。
		item, ok := wanted[strings.TrimSpace(result.Key)]
		if !ok {
			// key 缺席或对不上已知条目：按行号兜底定位是哪个条目。
			if lineNumber-1 >= len(order) {
				return nil
			}
			candidate, exists := wanted[order[lineNumber-1]]
			if !exists || !matchResultToItem(lineNumber, result, candidate) {
				return nil
			}
			item, ok = candidate, true
		}
		if !ok || emitted[item.CustomID] {
			return nil
		}
		emitted[item.CustomID] = true
		for index, image := range result.Images {
			name := item.CustomID
			if index > 0 {
				// Extra artifact names cannot collide with another item's primary
				// entry, even after the handler normalizes ZIP filenames.
				name = fmt.Sprintf("artifact_%d_%d", item.SourceLineNumber, index+1)
				for reserved[name] {
					name = "_" + name
				}
				reserved[name] = true
			}
			sendErr = onImage(ItemImage{CustomID: name, ItemID: item.CustomID, ArtifactIndex: index, Role: image.Role, MimeType: image.MimeType, Data: image.Data})
			if sendErr != nil {
				return errStopResultScan
			}
		}
		if len(emitted) == len(wanted) {
			// 全部出图了，剩下的行不用再读。
			return errStopResultScan
		}
		return nil
	})

	// 回调的错优先：它说明客户端已经走了，此时上游的读取错误没有意义。
	if sendErr != nil {
		return sendErr
	}
	return parseErr
}

// matchResultToItem 判定一行结果是否属于某个子项。
//
// 规则只有两条，顺序固定：
//  1. 结果带 key → 必须与 custom_id 精确相等。key 是上游唯一承诺的对应关系，
//     对不上就是别的东西，哪怕行号碰巧对上也不能认。
//  2. 结果不带 key → 按**提交时的物理行号**定位（SourceLineNumber）。
//     没记行号的行只能靠顺序，此时退回"结果流的第 N 行 = 第 N 个条目"。
//
// 【为什么两条路径必须共用】索引（worker）与取图（content）各写一套匹配逻辑，
// 迟早会一个按 key、一个按顺序，于是列表里显示的图和打包下载的图对不上。
func matchResultToItem(lineNumber int, result ParsedResult, item model.BatchImageItem) bool {
	if key := strings.TrimSpace(result.Key); key != "" {
		return key == item.CustomID
	}
	if item.SourceLineNumber > 0 {
		return lineNumber == item.SourceLineNumber
	}
	return false
}
