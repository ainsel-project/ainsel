import { describe, it } from "node:test";

import assert from "node:assert/strict";

import {
	canonicalToolName,
	registerToolNameRepair,
	repairToolCallNames,
} from "./tool-name-repair.ts";

const listPullRequests = "mcp__forgejo-apps-mcp__list_repo_pull_requests";
const pullRequestStatus = "mcp__forgejo-apps-mcp__get_pull_request_status";
const tools = [{ name: listPullRequests }, { name: pullRequestStatus }];

function assistantWith(...names: string[]): any {
	return {
		role: "assistant",
		content: names.map((name, index) => ({
			type: "toolCall",
			id: `call-${index}`,
			name,
			arguments: {},
		})),
	};
}

describe("tool name repair", () => {
	it("repairs both observed space and case variants to the registered names", () => {
		const message = assistantWith(
			"mcp__forgejo apps-mcp__list_repo_pull_requests",
			"mcp__forgejo Apps MCP__get_pull_request_status",
		);

		const repaired = repairToolCallNames(message, tools);

		assert.equal(repaired.content[0].name, listPullRequests);
		assert.equal(repaired.content[1].name, pullRequestStatus);
		assert.equal(message.content[0].name, "mcp__forgejo apps-mcp__list_repo_pull_requests");
	});

	it("leaves unknown and ambiguous names unchanged", () => {
		const ambiguousTools = [
			{ name: listPullRequests },
			{ name: listPullRequests.toUpperCase() },
		];
		const message = assistantWith(
			"mcp__forgejo apps-mcp__list_repo_pull_requests",
			"mcp__forgejo apps-mcp__not_a_tool",
		);

		const repaired = repairToolCallNames(message, ambiguousTools);

		assert.equal(repaired, message);
		assert.equal(repaired.content[0].name, "mcp__forgejo apps-mcp__list_repo_pull_requests");
		assert.equal(repaired.content[1].name, "mcp__forgejo apps-mcp__not_a_tool");
	});

	it("does not change an already registered call", () => {
		const message = assistantWith(listPullRequests);
		assert.equal(repairToolCallNames(message, tools), message);
		assert.equal(canonicalToolName(listPullRequests, tools), listPullRequests);
	});

	it("returns a replacement from the message_end handler", async () => {
		let handler: any;
		const pi = {
			getAllTools: () => tools,
			on: (event: string, callback: any) => {
				assert.equal(event, "message_end");
				handler = callback;
			},
		};
		registerToolNameRepair(pi as any);
		const message = assistantWith("mcp__forgejo apps-mcp__list_repo_pull_requests");

		const result = await handler({ message });

		assert.equal(result.message.content[0].name, listPullRequests);
	});
});
