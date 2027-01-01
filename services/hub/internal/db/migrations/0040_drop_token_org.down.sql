-- Restore the org columns migrations 0024 and 0038 created. The values are
-- gone (they were derivable from repo); every row comes back with org = ''.
ALTER TABLE task_conversations
    ADD COLUMN IF NOT EXISTS org TEXT NOT NULL DEFAULT '';

ALTER TABLE token_rollups
    ADD COLUMN IF NOT EXISTS org TEXT NOT NULL DEFAULT '';
ALTER TABLE token_rollups DROP CONSTRAINT IF EXISTS token_rollups_pkey;
ALTER TABLE token_rollups
    ADD PRIMARY KEY (day, agent_name, org, repo, event_type, model);
