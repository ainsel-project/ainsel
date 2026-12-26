-- Revert the 0039 widening. Any mcp_server_force_deleted rows would fail the
-- validation scan and abort the downgrade loudly, by design.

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
        'plugin_api_write'
    ));
