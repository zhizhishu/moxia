# 批量生图：旧单核账与同库回退

升级/回退前先下线并排空原进程（包括队列和处于退款调用中的 worker）。禁止让两个版本共同推进同一批次。保留一致的数据库备份。新版自动对现有批次及回退期间新增的旧行接管：保留历史 hold/抢权时间供核对，旧 writer 读取的两列改为 `hold_amount=0, settled_at=-1`，无法抢权或按旧扫描谓词补退。新版继续使用 `wallet_hold, wallet_settled_at`。旧版前台的预扣/时间不代表真实账目，旧版不能清结已接管单，重新升级后用新版处理；不要手改哨兵。数据库触发器拒绝删除已接管但无结算收据或有欠款的父行，旧删除事务的子项删除也随之回滚。回退不要回滚表结构、移除触发器或以旧版 JSON 作为新账的恢复来源。

## 发现待核旧单（数据库运维，只读）

```sql
SELECT id, batch_id, owner_user_id, wallet_settled_at AS old_claim_time,
       wallet_hold AS nominal_hold, legacy_evidence, legacy_debit, legacy_paid
FROM batch_image_jobs
WHERE settled_at = -1 AND charge_receipt IS NULL AND settlement_receipt IS NULL
  AND status IN ('completed','cancelled','failed','output_deleted')
ORDER BY id;
```

缺少独立证据时，不动余额、不生成可支付债务、不物理删除。客户 metadata、报价、抢权戳、当前余额或角色都不是实扣/未退证明。即使能证实曾扣过钱，也不能用「没有找到退款日志」证明未退。单独核准与本任务、归属用户关联的系统交易或可复原的钱包审计记录：必须能确定实际扣额、原扣款桶/月卡窗口、已退总额（含手工补退）。保存独立审核凭证，为每单分配唯一引用。若无法确认就保留未决。只有在核验整段历史后才可填入明确的 0。

以下为管理员绑定参数的模板，非自动脚本；必须恰好命中一条，0 条则停止并重新查账。不更改任何钱包金额、名义预扣或原抢权时间。余额桶为 `balance`，窗口取 0；月卡桶为 `monthly`（原窗口标识存储在 billing_window_end，不能取当前用户窗口）。

```sql
UPDATE batch_image_jobs
SET legacy_evidence = :unique_audit_ref, legacy_debit = :verified_debit,
    legacy_paid = :verified_already_refunded, billing_bucket = :original_bucket,
    billing_window_end = :original_window_end
WHERE id = :id AND batch_id = :batch_id AND owner_user_id = :owner
  AND settled_at = -1 AND charge_receipt IS NULL AND settlement_receipt IS NULL
  AND legacy_evidence IS NULL AND legacy_debit IS NULL AND legacy_paid IS NULL;
```

下次启用的批图 worker 补扫与普通终态结算走同一个事务。只补「按实扣和交付计算的应退额 − 已核实退额」；全退过的旧单只记结算收据，不写第二笔退款。无法表示或归属钱包不存在时，只有**已核实**的剩余款进入 refund_owed_amount。此前已退额与重新实际入账额合计写 refunded_amount；新增系统退款流水只记本次真实钱包变化。证据互相矛盾时事务回滚，重新核对原始凭证，不手动改余额或伪造结算收据。新版管理员 JSON 备份保留核账来源、已退额和待核状态。
