import type { FingerprintProfile } from '@/api/endpoints/fingerprint-profile';

// claude_stabilize 三态：'follow' = 跟随全局（null），'on'/'off' = 显式布尔。
export type StabilizeChoice = 'follow' | 'on' | 'off';

export type ProfileDraft = {
    name: string;
    seed: string;
    claudeUserAgent: string;
    claudePackageVersion: string;
    claudeRuntimeVersion: string;
    claudeOS: string;
    claudeArch: string;
    claudeTimeout: string;
    claudeStabilize: StabilizeChoice;
    codexUserAgent: string;
    codexOriginator: string;
    codexBetaFeatures: string;
    genericUA: string;
};

export const emptyDraft: ProfileDraft = {
    name: '',
    seed: '',
    claudeUserAgent: '',
    claudePackageVersion: '',
    claudeRuntimeVersion: '',
    claudeOS: '',
    claudeArch: '',
    claudeTimeout: '',
    claudeStabilize: 'follow',
    codexUserAgent: '',
    codexOriginator: '',
    codexBetaFeatures: '',
    genericUA: '',
};

function stabilizeToChoice(value: boolean | null): StabilizeChoice {
    if (value === null || value === undefined) return 'follow';
    return value ? 'on' : 'off';
}

export function choiceToStabilize(choice: StabilizeChoice): boolean | null {
    if (choice === 'follow') return null;
    return choice === 'on';
}

export function profileToDraft(profile: FingerprintProfile): ProfileDraft {
    return {
        name: profile.name,
        seed: profile.seed,
        claudeUserAgent: profile.claude_user_agent,
        claudePackageVersion: profile.claude_package_version,
        claudeRuntimeVersion: profile.claude_runtime_version,
        claudeOS: profile.claude_os,
        claudeArch: profile.claude_arch,
        claudeTimeout: profile.claude_timeout,
        claudeStabilize: stabilizeToChoice(profile.claude_stabilize),
        codexUserAgent: profile.codex_user_agent,
        codexOriginator: profile.codex_originator,
        codexBetaFeatures: profile.codex_beta_features,
        genericUA: profile.generic_ua,
    };
}
