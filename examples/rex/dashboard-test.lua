-- Run from the Agenta checkout with lua examples/rex/dashboard-test.lua.
local action, selected, launched, focused
local listed = {}
local keys = {}
local answer
local commands = {}
local context = {session_id = "session:team", block_id = "block:worker", client_id = "client:rex"}

rex = {
    action = function(spec)
        action = spec.run
    end,
    bind = function(key, name)
        keys[key] = name
    end,
    call = function(method, args)
        assert(args.session_id == context.session_id)
        if method == "session.list_blocks" then
            return {blocks = listed}
        elseif method == "session.new_window" then
            launched = args
            return {window_id = "window:new", block_ids = {"block:new"}}
        elseif method == "session.focus_block" then
            focused = args.block_id
            return {}
        end
        error("Unexpected method " .. method)
    end,
    block = {call = function(creator, method, args)
        if method == "size" or method == "title" then
            assert(args.session_id == context.session_id and args.block_id == "block:new")
            commands[#commands + 1] = method
            if method == "size" then return {owner = context.client_id} end
            return {title = "Agenta Dashboard"}
        end
        assert(creator == "com.superlogical.terminal" and method == "process")
        assert(args.session_id == context.session_id and args.block_id == context.block_id)
        return {foreground = {cwd = "/project"}}
    end},
    client = {queue = function(name, args)
        commands[#commands + 1] = name
        assert(name == "session.select" and args.session_id == context.session_id)
        selected = args.window_id
    end},
    ui = {pick = function(options)
        assert(#options.items == 2)
        if not answer then return nil, "cancelled" end
        return options.items[answer]
    end},
}

dofile("examples/rex/dashboard.lua")
assert(keys["prefix/a"] == "agenta_dashboard")
assert(keys["terminal_prefix/a"] == "agenta_dashboard")

action(context)
assert(launched.window_label == "Agenta Dashboard")
assert(launched.focus == true, "the shortcut must activate the new dashboard tab")
assert(table.concat(commands, ",") == "size,title,session.select")
assert(launched.layout.block.options.cwd == "/project")
assert(table.concat(launched.layout.block.options.command, " ") ==
    "/usr/bin/env -u AGENTA_TOKEN -u AGENTA_MCP_TOKEN agenta dashboard")
assert(selected == "window:new")

listed = {
    {label = "Agenta Dashboard: gone", placement = "detached", block_id = "block:gone"},
    {label = "unrelated", placement = "placed", window_id = "window:worker", block_id = "block:worker"},
    {label = "Agenta Dashboard: gteam", placement = "placed", window_id = "window:dashboard", block_id = "block:dashboard"},
}
launched, selected = nil, nil
action(context)
assert(not launched and focused == "block:dashboard" and selected == "window:dashboard")

listed[#listed + 1] = {
    label = "Agenta Dashboard: gother", placement = "placed", window_id = "window:other", block_id = "block:other",
}
selected = nil
action(context)
assert(not selected, "cancelling the picker changed focus")
answer = 2
action(context)
assert(focused == "block:other" and selected == "window:other")
