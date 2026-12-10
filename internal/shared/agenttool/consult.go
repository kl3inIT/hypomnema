package agenttool

import "slices"

// ToolAskBot is a Bot's question to another Bot (issue #2250): `ask_bot(bot, question)`, after OpenMausBot's
// coordinate_bots consult (server/drivers/agents-catalog.ts). It returns at once; the asked Bot's answer comes to the
// chat as a wake-up, so the asking Bot ends its turn and never polls (as request_connection, ToolRequestConnection).
// Only a Bot's pi in a chat with the owner gets it, with the Bots on its list, and never a chat that answers a question
// (one hop).
const ToolAskBot = "ask_bot"

// ConsultRefusal answers a tool a work chat, where a Bot answers another Bot's question, may not use.
const ConsultRefusal = "This chat answers another Bot's question and only reads; it was not run. Answer from what " +
	"you know or can read here."

// consultTools are the tools of a work chat (issue #2250): what reads, and nothing that changes anything. memory is
// offered with view only (the server refuses every other command), the Inbox with its reads, and the web with its two
// tools, not the gateway's others. No ask_bot, no secret, no browser, no remote MCP tool.
var consultTools = []string{
	ToolMemory,
	ToolInboxList, ToolInboxGet,
	ToolMeetingList, ToolMeetingGet,
	ToolChatSearch,
	ToolSupersetDashboards, ToolSupersetDashboard, ToolSupersetChartData, ToolSupersetFilterValues,
	ToolWebSearch, ToolWebFetch,
}

// ConsultTools are the tools a work chat is listed, and may call.
func ConsultTools() []string { return slices.Clone(consultTools) }

// ConsultAllows says whether a tool may be used in a work chat. It is checked both when the tools are listed and when
// one is called, before any other rule, so no later rule (a remote MCP tool is let through by its Connection) widens it.
func ConsultAllows(tool string) bool { return slices.Contains(consultTools, tool) }
