-- The pages the owner opened from the menu (issue #3081): a remote MCP server's tool with a global entrypoint, called
-- on the owner's click and shown with no chat, Bot or message. One is kept for each entry, so that a reload shows it
-- without a call; opening the entry again replaces it, and removing the Connection deletes it. Its page is kept here
-- and not in mcp_app_pages, whose pages go with the chats' apps.

-- +goose Up
CREATE TABLE mcp_app_views (
    id             TEXT    NOT NULL PRIMARY KEY,
    -- The Connection mcp:<label> and the tool's own name, with the address the server had: a page never calls the
    -- tools of a server the label was moved to since.
    label          TEXT    NOT NULL,
    tool           TEXT    NOT NULL,
    address        TEXT    NOT NULL,
    title          TEXT    NOT NULL,
    resource_uri   TEXT    NOT NULL CHECK (resource_uri LIKE 'ui://%'),
    html           TEXT    NOT NULL,
    -- As mcp_apps has them (00248).
    csp            TEXT    NOT NULL DEFAULT '{}',
    prefers_border INTEGER CHECK (prefers_border IN (0, 1)),
    tool_result    TEXT    NOT NULL,
    opened_at      INTEGER NOT NULL,
    UNIQUE (label, tool)
) STRICT;

-- +goose Down
DROP TABLE mcp_app_views;
