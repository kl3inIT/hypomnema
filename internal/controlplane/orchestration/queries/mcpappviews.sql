-- name: PutMCPAppView :one
-- The page an entry was opened with (issue #3081). An entry opened again keeps its id, so a tab that still shows it
-- can go on calling, unless its server is at another address now: the old page is then another server's.
INSERT INTO mcp_app_views (id, label, tool, address, title, resource_uri, html, csp, prefers_border, tool_result,
                           opened_at)
VALUES (@id, @label, @tool, @address, @title, @resource_uri, @html, @csp, @prefers_border, @tool_result, @now)
ON CONFLICT (label, tool) DO UPDATE SET
    id = CASE WHEN mcp_app_views.address = excluded.address THEN mcp_app_views.id ELSE excluded.id END,
    address = excluded.address, title = excluded.title, resource_uri = excluded.resource_uri, html = excluded.html,
    csp = excluded.csp, prefers_border = excluded.prefers_border, tool_result = excluded.tool_result,
    opened_at = excluded.opened_at
RETURNING *;

-- name: GetMCPAppView :one
SELECT * FROM mcp_app_views WHERE id = @id;

-- name: MCPAppViewOf :one
SELECT * FROM mcp_app_views WHERE label = @label AND tool = @tool;

-- name: DeleteMCPAppViewsOf :exec
DELETE FROM mcp_app_views WHERE label = @label;
