-- Daily token rollup (issue #417): the conversation rows behind the token
-- panels are pruned after a week, which caps every cost report at 7 days.
-- This table keeps the aggregates long after the rows — and their message
-- content — are gone: one row per (UTC day, agent, subject, event type,
-- model) with the four token components pi reports, the priced cost, the
-- invocation count, and presence flags for the cache/cost figures.
--
-- The cache/cost presence flags (issue #75) are stored, not re-derived: a
-- summed NULL must never read as a measured 0, and once ON CONFLICT DO
-- NOTHING consolidates a day the original per-row NULLs no longer exist to
-- re-count. cache_reported/cost_reported are computed with the same
-- COUNT(col) > 0 rule every store query uses.
--
-- The sweep that fills this table is idempotent per day (INSERT ... ON
-- CONFLICT DO NOTHING, first writer wins), so restarts and re-runs never
-- double count. Subject columns are the opaque strings migration 0024
-- added; '' is a real value (subject unknown) and groups like it does in
-- task_conversations today.
CREATE TABLE token_rollups (
    day                DATE NOT NULL,
    agent_name         TEXT NOT NULL DEFAULT '',
    org                TEXT NOT NULL DEFAULT '',
    repo               TEXT NOT NULL DEFAULT '',
    event_type         TEXT NOT NULL DEFAULT '',
    model              TEXT NOT NULL DEFAULT '',
    input_tokens       BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd           DOUBLE PRECISION NOT NULL DEFAULT 0,
    invocations        BIGINT NOT NULL DEFAULT 0,
    cache_reported     BOOLEAN NOT NULL DEFAULT false,
    cost_reported      BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (day, agent_name, org, repo, event_type, model)
);
