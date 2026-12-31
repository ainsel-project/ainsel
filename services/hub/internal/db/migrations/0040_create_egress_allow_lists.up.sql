-- Egress allow-lists per platform, group and agent (issue #478). One row per
-- level that restricts anything: a missing row is an empty list, which allows
-- every destination at that level. scope_id is '' for the platform, the group
-- id for a group and the Agent resource name for an agent.
CREATE TABLE egress_allow_lists (
    scope      TEXT NOT NULL CHECK (scope IN ('platform', 'group', 'agent')),
    scope_id   TEXT NOT NULL,
    domains    TEXT[] NOT NULL DEFAULT '{}',
    presets    TEXT[] NOT NULL DEFAULT '{}',
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, scope_id),
    CHECK ((scope = 'platform') = (scope_id = ''))
);

-- A group's list goes with the group.
CREATE FUNCTION egress_allow_lists_drop_group() RETURNS trigger AS $$
BEGIN
    DELETE FROM egress_allow_lists WHERE scope = 'group' AND scope_id = OLD.id;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER groups_drop_egress_allow_list
    AFTER DELETE ON groups
    FOR EACH ROW EXECUTE FUNCTION egress_allow_lists_drop_group();

-- Every change to a list is an audit event. Same drop-and-re-add pattern as
-- 0039; existing rows still satisfy the new constraint.
ALTER TABLE auth_events
    DROP CONSTRAINT auth_events_event_type_check;

ALTER TABLE auth_events
    ADD CONSTRAINT auth_events_event_type_check
    CHECK (event_type IN (
        'auth_login',
        'auth_login_failed',
        'auth_password_changed',
        'user_created',
        'user_password_reset',
        'user_deleted',
        'plugin_installed',
        'plugin_uninstalled',
        'plugin_enabled',
        'plugin_disabled',
        'plugin_permissions_approved',
        'plugin_group_access_changed',
        'plugin_api_write',
        'mcp_server_force_deleted',
        'egress_allow_list_changed'
    ));
