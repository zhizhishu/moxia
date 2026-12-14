import { create } from 'zustand';
import { useNavStore } from '../navbar/nav-store';

export const useRiskAuditPreset = create<{ logId?: number }>(() => ({}));

export function openAuditRecords(logId: number) {
    useRiskAuditPreset.setState({ logId });
    useNavStore.getState().setActiveItem('risk-audit');
}
