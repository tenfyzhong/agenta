-- Load this file from init.lua after defining the prefix modes.
-- Set agenta to an absolute path if the Rex server cannot find it on PATH.
local agenta = "agenta"
local title = "Agenta Dashboard"
local prefix = title .. ": "

local function choose_dashboard(blocks)
    local by_label = {}
    local labels = {}
    for _, block in ipairs(blocks) do
        local label = block.label or ""
        if block.placement == "placed" and block.window_id and block.block_id and
            label:sub(1, #prefix) == prefix then
            local choice = label:sub(#prefix + 1) .. " · " .. block.block_id:sub(-6)
            labels[#labels + 1] = choice
            by_label[choice] = block
        end
    end
    if #labels <= 1 then
        return by_label[labels[1]], #labels == 0
    end
    local choice, reason, detail = rex.ui.pick{
        title = "Choose an Agenta Dashboard", items = labels, confirm = "Open",
    }
    if not choice and reason ~= "cancelled" then
        error(detail or reason or "The dashboard picker is unavailable", 0)
    end
    return by_label[choice], false
end

-- Rex can return a new window before the app knows its ID. Wait only on
-- creation, and still try selection on older clients or a slow startup.
local function wait_for_tab(ctx, block_id)
    if not ctx.client_id or not block_id then return end
    local target = {session_id = ctx.session_id, block_id = block_id}
    for _, delay in ipairs({"0.01", "0.02", "0.04", "0.08", "0.16"}) do
        local size = rex.block.call("com.superlogical.terminal", "size", target)
        if size and size.owner == ctx.client_id then
            local terminal = rex.block.call("com.superlogical.terminal", "title", target)
            if terminal and terminal.title == title then return end
        end
        -- The configuration VM lacks the script-only rex.sleep function.
        local pause = rex.exec({"/bin/sleep", delay})
        if not pause or not pause.ok then return end
    end
end

local function open_dashboard(ctx)
    if not ctx.session_id then return end

    local result, err = rex.call("session.list_blocks", {session_id = ctx.session_id})
    assert(result, err)
    local block, needs_tab = choose_dashboard(result.blocks or {})
    local window
    if block then
        local focused, focus_err = rex.call("session.focus_block", {
            session_id = ctx.session_id, block_id = block.block_id,
        })
        assert(focused, focus_err)
        window = block.window_id
    elseif needs_tab then
        local options = {
            shell = "none",
            command = {"/usr/bin/env", "-u", "AGENTA_TOKEN", "-u", "AGENTA_MCP_TOKEN", agenta, "dashboard"},
            exit = {on_completion = true},
        }
        if ctx.block_id then
            local process = rex.block.call("com.superlogical.terminal", "process", {
                session_id = ctx.session_id, block_id = ctx.block_id,
            })
            options.cwd = process and process.foreground and process.foreground.cwd or nil
        end
        local created, create_err = rex.call("session.new_window", {
            session_id = ctx.session_id, window_label = title, focus = true,
            layout = {block = {
                flavor = "com.superlogical.terminal.shell",
                label = prefix .. "Team picker",
                options = options,
            }},
        })
        assert(created, create_err)
        window = created.window_id
        wait_for_tab(ctx, created.block_ids and created.block_ids[1])
    end
    if window then
        rex.client.queue("session.select", {session_id = ctx.session_id, window_id = window})
    end
end

rex.action({name = "agenta_dashboard", title = "Open Agenta Dashboard", run = open_dashboard})
rex.bind("prefix/a", "agenta_dashboard")
rex.bind("terminal_prefix/a", "agenta_dashboard")
