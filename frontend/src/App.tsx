import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom'
import { AuthProvider } from './auth/AuthProvider'
import { RequireAuth } from './auth/RequireAuth'
import { Layout } from './layout/Layout'
import { LoginLayout } from './layout/LoginLayout'
import { AgentWizard } from './pages/agents/AgentWizard'
import { AgentWorkspace, AgentListPage } from './pages/agents/workspace/AgentWorkspace'
import { OverviewSection } from './pages/agents/workspace/OverviewSection'
import { LegacyEditRedirect, SectionRoute } from './pages/agents/workspace/sectionPages'
import { Callback } from './pages/auth/Callback'
import { ForcedPasswordChange } from './pages/auth/ForcedPasswordChange'
import { ConnectorDetail } from './pages/connectors/ConnectorDetail'
import { ConnectorForm } from './pages/connectors/ConnectorForm'
import { ConnectorList } from './pages/connectors/ConnectorList'
import { Dashboard } from './pages/dashboard/Dashboard'
import { Activity } from './pages/activity/Activity'
import { DocsPage } from './pages/docs/DocsPage'
import { ChatRedirect } from './pages/chat/ChatRedirect'
import { ImageDetailPage as ImageDetail } from './pages/images/ImageDetailPage'
import { ImageList } from './pages/images/ImageList'
import { Login } from './pages/login/Login'
import { ChannelsPage } from './pages/channels/ChannelsPage'
import { ChannelDetailPage } from './pages/channels/ChannelDetailPage'
import { Observability } from './pages/observability/Observability'
import { EventsDetail } from './pages/observability/events/EventsDetail'
import { EventView } from './pages/observability/events/EventView'
import { RoutingDetail } from './pages/observability/routing/RoutingDetail'
import { ErrorsDetail } from './pages/observability/errors/ErrorsDetail'
import { TokensDetail } from './pages/observability/tokens/TokensDetail'
import { PersonaDetail } from './pages/personas/PersonaDetail'
import { PersonaForm } from './pages/personas/PersonaForm'
import { PersonaList } from './pages/personas/PersonaList'
import { SettingsLayout } from './pages/settings/SettingsLayout'
import { Profile } from './pages/profile/Profile'
import { UserList } from './pages/users/UserList'
import { AuditEvents } from './pages/audit/AuditEvents'
import { GroupDetail } from './pages/groups/GroupDetail'
import { GroupForm } from './pages/groups/GroupForm'
import { GroupList } from './pages/groups/GroupList'
import { MCPServerList } from './pages/mcp-servers/MCPServerList'
import { MCPServerForm } from './pages/mcp-servers/MCPServerForm'
import { EgressSettings } from './pages/settings/EgressSettings'
import { SkillList } from './pages/skills/SkillList'
import { SkillForm } from './pages/skills/SkillForm'
import { SkillDetail } from './pages/skills/SkillDetail'
import { PluginPage } from './plugins/PluginPage'
import { PluginList } from './pages/plugins/PluginList'
import { PluginDetail } from './pages/plugins/PluginDetail'
import { PluginsWorkspace } from './pages/plugins/PluginsWorkspace'

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: false,
      staleTime: 30_000,
      refetchOnWindowFocus: false,
    },
  },
})

// React Router needs basename WITHOUT trailing slash; BASE_URL has one.
const routerBasename = import.meta.env.BASE_URL.replace(/\/$/, '') || undefined

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <BrowserRouter basename={routerBasename}>
        <AuthProvider>
          <Routes>
            <Route element={<LoginLayout />}>
              <Route path="/login" element={<Login />} />
              <Route path="/auth/callback" element={<Callback />} />
              {/* Outside the app shell on purpose: a local account that still
                  holds an issued password has no console to render (issue #113). */}
              <Route path="/change-password" element={<ForcedPasswordChange />} />
            </Route>

            <Route
              element={
                <RequireAuth>
                  <Layout />
                </RequireAuth>
              }
            >
              <Route path="/dashboard" element={<Dashboard />} />

              {/* Chat lives inside each agent; these keep old links working. */}
              <Route path="/chat" element={<Navigate to="/agents" replace />} />
              <Route path="/chat/:id" element={<ChatRedirect />} />

              <Route path="/agents" element={<AgentListPage />} />
              <Route path="/agents/new" element={<AgentWizard />} />
              <Route path="/agents/:id" element={<AgentWorkspace />}>
                <Route index element={<OverviewSection />} />
                <Route path=":section" element={<SectionRoute />} />
              </Route>
              <Route path="/agents/:id/edit" element={<LegacyEditRedirect />} />

              <Route path="/personas" element={<PersonaList />} />
              <Route path="/personas/new" element={<PersonaForm />} />
              <Route path="/personas/:id" element={<PersonaDetail />} />
              <Route path="/personas/:id/edit" element={<PersonaForm />} />

              <Route path="/agent-images" element={<ImageList />} />
              <Route path="/agent-images/new" element={<ImageDetail />} />
              <Route path="/agent-images/:id" element={<ImageDetail />} />
              <Route path="/agent-images/:id/edit" element={<ImageDetail />} />

              <Route path="/connectors" element={<ConnectorList />} />
              <Route path="/connectors/new" element={<ConnectorForm />} />
              <Route path="/connectors/:id" element={<ConnectorDetail />} />
              <Route path="/connectors/:id/edit" element={<ConnectorForm />} />

              <Route path="/skills" element={<SkillList />} />
              <Route path="/skills/new" element={<SkillForm />} />
              <Route path="/skills/:id" element={<SkillDetail />} />
              <Route path="/skills/:id/edit" element={<SkillForm />} />

              <Route path="/profile" element={<Profile />} />
              <Route path="/users" element={<UserList />} />
              <Route path="/audit" element={<AuditEvents />} />
              <Route path="/groups" element={<GroupList />} />
              <Route path="/groups/new" element={<GroupForm />} />
              <Route path="/groups/:id" element={<GroupDetail />} />
              <Route path="/groups/:id/edit" element={<GroupForm />} />

              <Route path="/error-log" element={<Navigate to="/observability/errors" replace />} />

              <Route path="/activity" element={<Activity />} />
              <Route path="/channels" element={<ChannelsPage />} />
              <Route path="/channels/:id" element={<ChannelDetailPage />} />
              <Route path="/observability" element={<Observability />} />
              <Route path="/observability/events" element={<EventsDetail />} />
              <Route path="/observability/events/:id" element={<EventView />} />
              <Route path="/observability/routing" element={<RoutingDetail />} />
              <Route path="/observability/errors" element={<ErrorsDetail />} />
              <Route path="/observability/tokens" element={<TokensDetail />} />
              <Route path="/docs" element={<DocsPage />} />
              <Route path="/docs/*" element={<DocsPage />} />
              <Route path="/settings" element={<SettingsLayout />}>
                <Route index element={<Navigate to="mcp-servers" replace />} />
                <Route path="mcp-servers" element={<MCPServerList />} />
                <Route path="mcp-servers/new" element={<MCPServerForm />} />
                <Route path="mcp-servers/:name" element={<MCPServerForm />} />
                <Route path="egress" element={<EgressSettings />} />
              </Route>
              {/* All plugin surfaces share the roster-sidebar workspace
                  (issue #211): the Plugins spine button opens it, and the
                  roster survives deep links into plugin pages. */}
              <Route element={<PluginsWorkspace />}>
                <Route path="/plugins" element={<PluginList />} />
                <Route path="/plugins/:id" element={<PluginDetail />} />
                <Route path="/p/:pluginId/*" element={<PluginPage />} />
              </Route>
            </Route>

            <Route path="/" element={<Navigate to="/dashboard" replace />} />
            <Route path="*" element={<Navigate to="/dashboard" replace />} />
          </Routes>
        </AuthProvider>
      </BrowserRouter>
    </QueryClientProvider>
  )
}
