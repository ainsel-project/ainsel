-- Widen the auth_events event_type check for the admin force-delete audit
-- event (issue #427): an admin force-deleting a plugin-managed MCP row
-- records mcp_server_force_deleted. Same drop-and-re-add pattern as 0032;
-- existing rows still satisfy the new constraint.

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
