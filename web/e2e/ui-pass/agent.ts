import type { PutAgentManifestRequestV1 } from '../../src/schema/admin';
import { listChannelsResponse } from '../../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse } from '../../src/schema/credential';
import { call, ok, type World } from '../world';
import type { Member } from '../voice-world';

// Seat an agent in the capture channel and give it only the grants it will use,
// as in 71-agent-images.spec.ts and the Go approval dogfood.
export async function makeAgent(world: World, channel: string, readerToken: string): Promise<Member & { readonly channelId: number }> {
  const owner = world.tokens.operator;
  const name = 'release-bot';
  const { channels } = await ok(world, readerToken, 'GET', '/v1/channels', listChannelsResponse);
  const channelId = channels.find((entry) => entry.name === channel)?.id;
  if (channelId === undefined) throw new Error(`No #${channel} for the capture agent`);
  const { principal } = await ok(world, owner, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'agent', name });
  const path = `/v1/principals/${String(principal.id)}`;
  const joined = await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(principal.id)}`, { can_decide: false });
  if (joined.status !== 204) throw new Error(`Agent channel membership returned HTTP ${String(joined.status)}`);
  const manifest: PutAgentManifestRequestV1 = {
    display_name: name,
    tier: 'C',
    capabilities: ['messages.post', 'approvals.request', 'approvals.check'],
    channels: [{ channel_id: channelId, permissions: ['read', 'post'] }],
  };
  const granted = await call(world, owner, 'PUT', `${path}/manifest`, manifest);
  if (granted.status !== 201 && granted.status !== 200) throw new Error(`Agent manifest returned HTTP ${String(granted.status)}`);
  const { token } = await ok(world, owner, 'POST', `${path}/credentials`, createCredentialResponseV1, { label: 'UI pass' });
  return { id: principal.id, name, token, channelId };
}

// Like the agent image spec, use a stateless tools/call on the real MCP door.
export async function callAgent(world: World, token: string, name: string, args: Record<string, unknown>): Promise<unknown> {
  const response = await fetch(`${world.origin}/mcp`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } }),
    signal: AbortSignal.timeout(10_000),
  });
  if (!response.ok) throw new Error(`${name} returned HTTP ${String(response.status)}`);
  const { result, error } = (await response.json()) as {
    result?: { isError?: boolean; content?: { text?: string }[]; structuredContent?: unknown };
    error?: { code?: number };
  };
  if (result === undefined) throw new Error(`${name} returned MCP error ${String(error?.code)}`);
  if (result.isError === true) throw new Error(`${name}: ${result.content?.[0]?.text ?? 'MCP tool failed'}`);
  return result.structuredContent;
}
