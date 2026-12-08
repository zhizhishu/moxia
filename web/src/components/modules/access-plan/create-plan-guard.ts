/**
 * Creation guards for the plan list.
 *
 * The list hook defaults its data to `[]`, so a loading or failed first request looks exactly
 * like "there are no plans". Treating that as empty would (a) enable a create form that the
 * server cannot authorize yet and (b) let the new plan claim `is_default` even though the
 * server may already have a default. These helpers make "resolved successfully" explicit.
 */

export function isPlanListReady(status: { isSuccess: boolean; hasData: boolean }): boolean {
    return status.isSuccess && status.hasData;
}

/** Only a resolved, genuinely empty list may mark the new plan as the default plan. */
export function shouldCreateAsDefault(status: { listReady: boolean; planCount: number }): boolean {
    return status.listReady && status.planCount === 0;
}
