ALTER TABLE pricing_configs
 ADD COLUMN IF NOT EXISTS deepseek_ocr_price_per_1k_pages numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_tts_price_per_10k_chars numeric(20,8),
 ADD COLUMN IF NOT EXISTS deepseek_asr_price_per_hour numeric(20,8);
