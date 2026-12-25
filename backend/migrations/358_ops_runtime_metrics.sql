ALTER TABLE ops_system_metrics
    ADD COLUMN IF NOT EXISTS runtime_metrics DOUBLE PRECISION[];
