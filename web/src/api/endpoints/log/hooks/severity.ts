import type { RelayLog, RelayLogSeverity } from './types';
import { classifyRelayLogSeverity } from '../../log-severity';

export function getRelayLogSeverity(log: RelayLog): RelayLogSeverity {
    // 与后端 model.ClassifyRelayLogSeverity（Go strings.TrimSpace）同一条规则。
    // trim() 吃掉空格和 \t \n \r \f \v；不要改成只剥空格，否则和落库的 severity 列分叉。
    return classifyRelayLogSeverity(log);
}
