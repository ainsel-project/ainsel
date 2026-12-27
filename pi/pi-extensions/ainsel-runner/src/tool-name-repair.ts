import type { ExtensionAPI, MessageEndEvent } from "@earendil-works/pi-coding-agent";

type AgentMessage = MessageEndEvent["message"];
type RegisteredTool = { name: string };

/** Compare model-generated names without changing the registered spelling. */
function normalizeToolName(name: string): string {
	return name.trim().replace(/\s+/g, "-").toLowerCase();
}

/** Return the registered name when the generated name identifies it uniquely. */
export function canonicalToolName(name: string, tools: readonly RegisteredTool[]): string {
	if (tools.some((tool) => tool.name === name)) return name;

	const normalized = normalizeToolName(name);
	const matches = tools.filter((tool) => normalizeToolName(tool.name) === normalized);
	return matches.length === 1 ? matches[0].name : name;
}

/** Repair assistant tool calls before pi executes them or replays them to the provider. */
export function repairToolCallNames(
	message: AgentMessage,
	tools: readonly RegisteredTool[],
): AgentMessage {
	if (message.role !== "assistant" || !Array.isArray(message.content)) return message;

	let changed = false;
	const content = message.content.map((block) => {
		if (block.type !== "toolCall") return block;
		const name = canonicalToolName(block.name, tools);
		if (name === block.name) return block;
		changed = true;
		return { ...block, name };
	});

	if (!changed) return message;
	return { ...message, content };
}

/** Register the repair before the runner's transcript-capture message_end handler. */
export function registerToolNameRepair(pi: ExtensionAPI): void {
	pi.on("message_end", (event) => {
		const message = repairToolCallNames(event.message, pi.getAllTools());
		return message === event.message ? undefined : { message };
	});
}
