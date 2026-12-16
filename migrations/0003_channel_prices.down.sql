-- 回滚：删除渠道模型定价表（显式价能力消失后，数据面回落到全局定价 × 倍率）
DROP TABLE IF EXISTS channel_prices;