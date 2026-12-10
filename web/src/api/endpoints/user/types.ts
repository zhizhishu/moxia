import type { AccessPlan } from '../access-plan';

/**
 * 用户登录请求
 */
export interface UserLoginRequest {
    username: string;
    password: string;
    expire: number; // token 过期时间（秒）
}

export interface UserRegisterRequest {
    username: string;
    password: string;
    invite_code?: string;
    email?: string;
    verification_code?: string;
    expire: number;
}

export type UserRole = 'admin' | 'user';
export type UserStatus = 'active' | 'disabled';

export interface User {
    id: number;
    username: string;
    role: UserRole;
    status: UserStatus;
    balance: number;
    // 兼容后端字段：前端按“每日额度 / 今日已用 / 到期 / 下次重置”展示。
    monthly_limit: number;
    monthly_used: number;
    monthly_expire_at: number;
    monthly_reset_at: number;
    /** 用户独立限速（优先级最高）：开关打开就无视方案与全站默认，只按这里的
     *  RPM（request_limit_requests，每周期最多几次请求）/ TPM（request_limit_tpm，每分钟最多几个 token，
     *  固定 60 秒窗口）/ 窗口内成功数（request_limit_success）/ 最大并发数
     *  （request_limit_max_concurrent，同时进行中的请求数上限）。0 = 不限；
     *  window 为 0 时按 1 分钟计。 */
    request_limit_enabled?: boolean;
    request_limit_window_minutes?: number;
    request_limit_requests?: number;
    request_limit_success?: number;
    request_limit_tpm?: number;
    request_limit_max_concurrent?: number;
    daily_limit?: number;
    daily_used?: number;
    daily_remaining?: number;
    monthly_active?: boolean;
    monthly_status?: string;
    monthly_expire_at_iso?: string;
    monthly_reset_at_iso?: string;
    next_reset_at_iso?: string;
    days_left?: number;
    register_ip?: string;
    last_relay_ip?: string;
    last_relay_at: number;
    note?: string;
    email?: string;
    email_verified?: boolean;
    access_plan_ids?: number[];
    default_access_plan_id?: number;
    access_plans?: AccessPlan[];
    created_at?: number;
    updated_at?: number;
}

export interface UserRegistrationOptions {
    open_registration: boolean;
    invite_required: boolean;
    email_verification_enabled: boolean;
}

export type CheckInRewardMode = 'fixed' | 'random';

export interface UserCheckInStatus {
    enabled: boolean;
    checked_today: boolean;
    today: string;
    reward_mode: CheckInRewardMode;
    reward_amount: number;
    reward_min: number;
    reward_max: number;
    last_amount: number;
    balance: number;
    checked_at: number;
    next_check_in_at: number;
}

export interface UserCheckInResponse {
    user: User;
    status: UserCheckInStatus;
    reward: number;
}

/**
 * 用户登录响应
 */
export interface UserLoginResponse {
    token: string;
    expire_at: string; // ISO 8601 格式
    user: User;
}

/**
 * 修改密码请求
 */
export interface ChangePasswordRequest {
    old_password: string;
    new_password: string;
}

/**
 * 修改用户名请求
 */
export interface ChangeUsernameRequest {
    new_username: string;
}
