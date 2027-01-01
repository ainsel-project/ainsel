-- Drop the forge-specific org dimension from token rows (issue #418).
--
-- org was always the first "/" segment of repo, so it carried no
-- information of its own, and naming it put a forge's vocabulary into the
-- hub's data model. Grouping by owner is now a pattern over the opaque
-- subject (tokens/by-subject?group={}/**), which needs no column.
--
-- task_conversations.org (migration 0024) is simply dropped: no index covers
-- it and no query filters or groups by it.
ALTER TABLE task_conversations DROP COLUMN IF EXISTS org;

-- token_rollups.org (migration 0038) is part of the primary key, so the
-- rows are refolded onto the (day, agent_name, repo, event_type, model)
-- grain before the column goes. Two rows only share that grain when they
-- had the same repo under different org values, which the runner never
-- produced; summing them keeps every total intact either way, and the
-- presence flags are ORed as the readers already do.
CREATE TABLE token_rollups_refold (
    day               DATE        NOT NULL,
    agent_name        TEXT        NOT NULL,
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
    PRIMARY KEY (day, agent_name, repo, event_type, model)
);

INSERT INTO token_rollups_refold
    (day, agent_name, repo, event_type, model,
     input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
     cost_usd, invocations, cache_reported, cost_reported)
SELECT day, agent_name, repo, event_type, model,
    SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens),
    SUM(cost_usd), SUM(invocations), BOOL_OR(cache_reported), BOOL_OR(cost_reported)
FROM token_rollups
GROUP BY day, agent_name, repo, event_type, model;

DROP TABLE token_rollups;
ALTER TABLE token_rollups_refold RENAME TO token_rollups;
ALTER TABLE token_rollups RENAME CONSTRAINT token_rollups_refold_pkey TO token_rollups_pkey;
CREATE INDEX idx_token_rollups_day ON token_rollups (day);
