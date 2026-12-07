// Key 弹窗（新建 / 编辑）保存时发给 POST /api/v1/apikey/create|update 的整行体。
//
// 后端 model.APIKey 直接整行 Save：body 里没发的字段会被写回零值。所以这里只写弹窗里
// 真能改的字段，其余按「不能动」处理：
//   - 风控审查开关 / 阈值（request_audit / request_audit_threshold）是**退役字段**：
//     后端 model.APIKey 已不再声明它们（next-1129b，审查范围改成全局设置里的三档），
//     所以既不从草稿取、也不按原值回传——旧对象（比如升级前缓存在页面里的 Key）就算
//     还带着这两个键，也不会被拼进 body，更不会落库。
//   - 归属 user_id 与方案绑定只有管理员能改（普通用户传了后端也不认，这里干脆不发）。
//     方案绑定还多两条：新建没真勾过方案就不发（后端让 Key 跟随主人主档）；编辑时
//     「跟随主档」的 Key 没真动过方案也不发（否则一次改名就把它钉成显式绑定）。
//   - api_key / user_name / access_plans / last_used_* 是服务端派生或转发路径写的字段，
//     控制台保存不回传（发了也会被后端 Omit / 忽略）。
import type { APIKey, CreateAPIKeyRequest } from '@/api/endpoints/apikey';
import type { KeyFamily } from './key-filters';

export interface KeySaveInput {
    /** 正在编辑的 Key；新建时为 null。只用来判断是编辑还是新建，字段值一律从草稿取。 */
    existing: APIKey | null;
    isAdmin: boolean;
    name: string;
    userID?: number;
    enabled: boolean;
    /** Unix 秒，0 = 永不过期。 */
    expireAt: number;
    /** 花费上限，0 = 不限。 */
    maxCost: number;
    modelMode: 'all' | 'only';
    models: string[];
    families: KeyFamily[];
    /**
     * 协议模式：'all' = 不限制（存库是空数组 endpoint_families）；'allowlist' = 只放行 families（至少一项，
     * 空清单直接报错）。不传 = 老调用方：新建 / 真动过的编辑照发 families，其余同下面 familiesTouched 的规矩。
     */
    familyMode?: 'all' | 'allowlist';
    /**
     * 这次是否**真**改过协议（换模式 / 勾掉或勾上一个协议）。编辑时从 false 起：
     * 没动过就不发 endpoint_families——后端 nil 会保留原值，库里认不出的 / 不限制的
     * 配置不会被此刻看到的清单覆盖掉。
     */
    familiesTouched?: boolean;
    planIDs: number[];
    defaultPlanID?: number;
    /**
     * 管理员这次是否**真**要做一次显式方案写入（弹窗里勾方案 / 改默认项；编辑时换归属也算，
     * 因为那是「把这把 Key 迁到他的方案上」；新建时换归属不算，只是换人）。
     *  - 新建时不传 / false：一个方案字段都不发，后端按「跟随主人主档」落地；
     *  - 编辑时不传 / false：跟随主档的 Key 不发方案字段，显式绑定 / 老数据照发（见下）。
     */
    plansTouched?: boolean;
}

/**
 * endpoint_families 这一格该发什么（undefined = 不发，后端 nil 保留原值）：
 *  - 编辑且这次没真动过协议：一律不发（认不出的 / 不限制的原配置原样留着，不自动收窄也不自动放开）；
 *    老调用方也一样，“没声明动过”就不能拿此刻看到的清单去覆盖已经存下的配置。
 *  - “全部协议”（本次新建 / 真动过）：发空数组，这是唯一一种合法的 []。
 *  - 白名单（本次新建 / 真动过）：至少一项；空清单直接报错——
 *    既不能悄悄发成 []（那等于不限制），也不能干脆不发（新建时后端会漏成不限制）。
 *  - 老调用方（没传 familyMode）：照旧把传进来的 families 发出去。
 */
function endpointFamiliesPatch(input: KeySaveInput): KeyFamily[] | undefined {
    if (input.existing && input.familiesTouched !== true) return undefined;
    if (input.familyMode === 'all') return [];
    if (input.familyMode === 'allowlist' && input.families.length === 0) {
        throw new Error('endpoint_families: allowlist needs at least one family');
    }
    return input.families;
}

export function keySaveBody(input: KeySaveInput): CreateAPIKeyRequest {
    const body: CreateAPIKeyRequest = {
        name: input.name.trim(),
        user_id: input.isAdmin ? input.userID : undefined,
        enabled: input.enabled,
        expire_at: input.expireAt,
        max_cost: input.maxCost,
        supported_models: input.modelMode === 'only' ? input.models.join(',') : '',
    };
    const families = endpointFamiliesPatch(input);
    if (families !== undefined) body.endpoint_families = families;
    // 方案字段的坑（编辑）：后端 APIKeyUpdate 只要看到 access_plan_ids / default_access_plan_id，
    // 就会再走一次 APIKeyAccessPlanSet，把这把 Key 从「跟随主人主档」改成显式绑定
    // （内部会把 access_plan_follows_user 置 false）。所以「跟随主档」的 Key 只要管理员这
    // 一次没真动过方案（只改名 / 改额度 / 动开关），这两个字段就不能发；否则一次改名就把
    // 跟随关系钉死成此刻的子集，主人以后换主档这把 Key 也不会跟。
    // 真动过（plansTouched）才发——那时管理员的意图就是显式绑定。
    //
    // 新建同理，而且更简单：弹窗里「打开就带上的主人方案」只是给他看的初值，不是选择。
    // 没碰过方案（plansTouched !== true）就一个方案字段都不发，后端 APIKeyCreate 不碰方案，
    // 这把 Key 就是「跟随主人主档」；否则新建出来的 Key 一落地就被钉成显式绑定。
    const createFollowsOwnerPlan = !input.existing && input.plansTouched !== true;
    const followsOwnerPlanUntouched = input.existing?.access_plan_follows_user === true && input.plansTouched !== true;
    if (input.isAdmin && !createFollowsOwnerPlan && !followsOwnerPlanUntouched && input.planIDs.length > 0) {
        body.access_plan_ids = input.planIDs;
        body.default_access_plan_id = input.defaultPlanID && input.planIDs.includes(input.defaultPlanID)
            ? input.defaultPlanID
            : input.planIDs[0];
    }
    // 审查字段（request_audit / request_audit_threshold）不在这里拼：它们在 next-1129b 已退役，
    // 后端不再声明这两个字段。旧对象里带着也不回传。
    return body;
}
