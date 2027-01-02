-- Revert 0040. Any egress_allow_list_changed audit rows would fail the
-- validation scan and abort the downgrade loudly, by design (as in 0039).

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
        'mcp_server_force_deleted'
    ));

DROP TRIGGER IF EXISTS groups_drop_egress_allow_list ON groups;
DROP FUNCTION IF EXISTS egress_allow_lists_drop_group();
DROP TABLE IF EXISTS egress_allow_lists;
