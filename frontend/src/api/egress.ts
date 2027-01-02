import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from './client'

/** HTTPS egress allow-list of one level (platform, group or agent). An empty
 *  rule (no domains, no presets) allows every destination at that level. */
export type EgressRule = {
  domains: string[]
  presets: string[]
  updatedBy?: string
  updatedAt?: string
}

/** What a save sends: the rule without the hub-owned audit fields. */
export type EgressRuleInput = { domains: string[]; presets: string[] }

/** The preset names the hub knows. The domains each one stands for come from
 *  GET /egress/platform (`presets`). */
export const EGRESS_PRESETS = ['crates', 'github', 'goproxy', 'npm', 'pypi'] as const

export type PlatformEgress = {
  platform: EgressRule
  presets: Record<string, string[]>
  /** False when the egress proxy is off: lists are stored but not applied. */
  enforced: boolean
}

export type GroupEgress = {
  group: EgressRule
  platform: EgressRule
  enforced: boolean
}

export type AgentEgress = {
  agent: EgressRule
  groups: { id: string; name: string; rule: EgressRule }[]
  platform: EgressRule
  effective: { allowAll: boolean; domains: string[] }
  enforced: boolean
}

export function getPlatformEgress() {
  return request<PlatformEgress>('/egress/platform')
}

export function putPlatformEgress(body: EgressRuleInput) {
  return request<PlatformEgress>('/egress/platform', { method: 'PUT', body })
}

export function getGroupEgress(id: string) {
  return request<GroupEgress>(`/groups/${encodeURIComponent(id)}/egress`)
}

export function putGroupEgress(id: string, body: EgressRuleInput) {
  return request<GroupEgress>(`/groups/${encodeURIComponent(id)}/egress`, {
    method: 'PUT',
    body,
  })
}

export function getAgentEgress(name: string) {
  return request<AgentEgress>(`/agents/${encodeURIComponent(name)}/egress`)
}

export function putAgentEgress(name: string, body: EgressRuleInput) {
  return request<AgentEgress>(`/agents/${encodeURIComponent(name)}/egress`, {
    method: 'PUT',
    body,
  })
}

export function usePlatformEgress() {
  return useQuery({ queryKey: ['egress', 'platform'], queryFn: getPlatformEgress })
}

export function useGroupEgress(id: string | undefined) {
  return useQuery({
    queryKey: ['egress', 'group', id],
    queryFn: () => getGroupEgress(id as string),
    enabled: !!id,
  })
}

export function useAgentEgress(name: string | undefined) {
  return useQuery({
    queryKey: ['egress', 'agent', name],
    queryFn: () => getAgentEgress(name as string),
    enabled: !!name,
  })
}

// A change at one level alters what the levels below inherit, so every save
// refreshes all egress views.
export function useSavePlatformEgress() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: putPlatformEgress,
    onSuccess: () => qc.invalidateQueries({ queryKey: ['egress'] }),
  })
}

export function useSaveGroupEgress(id: string | undefined) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: EgressRuleInput) => putGroupEgress(id as string, body),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['egress'] }),
  })
}

export function useSaveAgentEgress(name: string | undefined) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: EgressRuleInput) => putAgentEgress(name as string, body),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['egress'] }),
  })
}
