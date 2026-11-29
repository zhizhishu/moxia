// Key 弹窗（新建 / 编辑）保存时发给 POST /api/v1/apikey/create|update 的整行体。
//
// 后端 model.APIKey 直接整行 Save：body 里没发的字段会被写回零值。所以这里只写弹窗里
// 真能改的字段，其余按「不能动」处理：
//   - 风控审查开关 / 阈值（request_audit / request_audit_threshold）**不归弹窗管**：开关阈值
//     只在风控审查页改。所以这两个值永远不从草稿取，编辑时按已加载的 Key 原值回传，避免
//     整行 Save 把它们清零；普通用户的响应里本来就没这两个字段（后端投影剔掉了），因此
//     普通用户保存时根本不带 —— 后端也会忽略普通用户传的审查字段。
//   - 归属 user_id 与方案绑定只有管理员能改（普通用户传了后端也不认，这里干脆不发）。
//   - api_key / user_name / access_plans / last_used_* 是服务端派生或转发路径写的字段，
//     控制台保存不回传（发了也会被后端 Omit / 忽略）。
import type { APIKey, CreateAPIKeyRequest } from '@/api/endpoints/apikey';
import type { KeyFamily } from './key-filters';

export interface KeySaveInput {
    /** 正在编辑的 Key；新建时为 null。 */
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
    planIDs: number[];
    defaultPlanID?: number;
}

export function keySaveBody(input: KeySaveInput): CreateAPIKeyRequest {
    const body: CreateAPIKeyRequest = {
        name: input.name.trim(),
        user_id: input.isAdmin ? input.userID : undefined,
        enabled: input.enabled,
        expire_at: input.expireAt,
        max_cost: input.maxCost,
        supported_models: input.modelMode === 'only' ? input.models.join(',') : '',
        endpoint_families: input.families,
    };
    if (input.isAdmin && input.planIDs.length > 0) {
        body.access_plan_ids = input.planIDs;
        body.default_access_plan_id = input.defaultPlanID && input.planIDs.includes(input.defaultPlanID)
            ? input.defaultPlanID
            : input.planIDs[0];
    }
    // 审查字段只按已加载的原值回传（编辑 + 管理员）；弹窗自己不产生这两个值，
    // 普通用户没有原值也不发。
    if (input.existing && input.isAdmin) {
        body.request_audit = input.existing.request_audit ?? false;
        body.request_audit_threshold = input.existing.request_audit_threshold ?? 0;
    }
    return body;
}
