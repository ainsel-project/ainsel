-- Daily token rollups (issue #417): token usage and cost history beyond the
-- 7-day raw retention. task_conversations is the high-volume table (one row
-- per message) and is pruned after ConversationRetention; this table keeps
-- the aggregate numbers — never message content — per completed UTC day, so
-- "what did a subject cost last month" stays answerable after the rows (and
-- their content) are gone.
--
-- One row per (day, agent_name, org, repo, event_type, model): the same
-- subject dimensions the conversation table carries, COALESCEd to '' so the
-- primary key holds (rows written before migration 0024 group under '').
--
-- Filled by the hub's hourly prune loop with INSERT ... ON CONFLICT DO
-- NOTHING, once a day is complete (day end <= now) and BEFORE conversation
-- rows age out: first writer wins, so a restart or a re-run never
-- double-counts. cache_reported / cost_reported snapshot the issue-#75
-- presence rule (COUNT(col) > 0) at rollup time — after consolidation a
-- summed NULL can no longer be told apart from a lost row, so a day whose
-- cost column was NULL everywhere rolls up to cost_reported = false, never
-- to a measured $0.
CREATE TABLE token_rollups (
    day               DATE        NOT NULL,
    agent_name        TEXT        NOT NULL,
    org               TEXT        NOT NULL,
    repo              TEXT        NOT NULL,
    event_type        TEXT        NOT NULL,
    model             TEXT        NOT NULL,
    input_tokens      BIGINT      NOT NULL DEFAULT 0,
    output_tokens     BIGINT      NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT      NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT     NOT NULL DEFAULT 0,
    cost_usd          DOUBLE PRECISION NOT NULL DEFAULT 0,
    invocations       INTEGER     NOT NULL DEFAULT 0,
    cache_reported    BOOLEAN     NOT NULL DEFAULT FALSE,
    cost_reported     BOOLEAN     NOT NULL DEFAULT FALSE,
    PRIMARY KEY (day, agent_name, org, repo, event_type, model)
);

-- Prune sweep and window scans: day-leading index.
CREATE INDEX idx_token_rollups_day ON token_rollups (day);
