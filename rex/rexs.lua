-- Rex Sessions in Rex: "Switch Session…" opens the switcher beside the pane
-- (a tab of its own on iPhone and iPad). Copy this file into ~/.config/rex/
-- and add to init.lua:
--
--     pcall(function() require("rexs").setup{ key = "ctrl+a>z" } end)
--
-- setup{ bin = "/path/to/rexs", key = "ctrl+a>z" } picks the program and
-- binds a key. Both are optional. A key sequence that starts with ctrl+a
-- also gets ctrl+a twice, which sends one ctrl+a to the terminal, so the
-- shell's start-of-line still works.

local M = {}

local config = { bin = nil }

local function home() return os.getenv("HOME") or "" end

-- bin finds rexs: Rex's own PATH may not have ~/.local/bin.
local function bin()
  if config.bin then return config.bin end
  for _, p in ipairs({
    home() .. "/.local/bin/rexs",
    "/opt/homebrew/bin/rexs",
    "/usr/local/bin/rexs",
  }) do
    local r = rex.exec({ "test", "-x", p }, { stdout = false, stderr = false })
    if r and r.ok then return p end
  end
  return "rexs"
end

rex.action{
  name = "rexs_open",
  title = "Switch Session…",
  description = "Every Rex session on this machine and your hosts, and what their agents are doing",
  category = "Rex Sessions",
  keywords = "rexs rex sessions switch worktree project sidebar navigator agents peek reply hosts",
  run = function(ctx)
    if not (ctx and ctx.block_id) then error("open Switch Session… from a pane", 0) end
    local cmd = { bin(), "open", "--block", ctx.block_id }
    if ctx.client_id then
      table.insert(cmd, "--client")
      table.insert(cmd, ctx.client_id)
    end
    local r, err = rex.exec(cmd, { timeout = 15 })
    if r == nil then error("couldn't run rexs: " .. tostring(err), 0) end
    if not r.ok then
      local msg = (r.stderr ~= "" and r.stderr or r.stdout):gsub("^rexs: ", ""):gsub("%s+$", "")
      error(msg ~= "" and msg or "rexs open failed", 0)
    end
  end,
}

function M.setup(opts)
  opts = opts or {}
  config.bin = opts.bin
  if opts.key then
    rex.bind(opts.key, "rexs_open")
    local prefix = opts.key:match("^(.-)>")
    if prefix then
      rex.bind(prefix .. ">" .. prefix, "pane.send_key", { key = prefix })
    end
  end
  return M
end

return M
