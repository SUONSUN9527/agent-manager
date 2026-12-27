-- Your own Lua, read when agent-manager starts. To try it, copy this file to
-- init.lua in the config directory and restart agent-manager.
--
-- It shows how many files each session has changed and not committed, and
-- binds z to the next session that has any.

local changed = {} -- session id to number of files

am.every(10, function()
  for _, session in ipairs(am.sessions()) do
    -- The option keeps this from getting in the way of an agent's own git.
    local command = { "git", "--no-optional-locks", "status", "--porcelain" }
    am.run(command, { directory = session.directory }, function(result)
      local files = 0
      for _ in result.stdout:gmatch("[^\n]+") do files = files + 1 end
      changed[session.id] = files
    end)
  end
end)

am.column(function(session)
  local files = changed[session.id] or 0
  if files > 0 then return { "±" .. files, "warn" } end
end)

am.key("z", "next with changes", function()
  local sessions, selected, at = am.sessions(), am.selected(), 0
  for i, session in ipairs(sessions) do
    if selected and session.id == selected.id then at = i end
  end
  for step = 1, #sessions do
    local session = sessions[(at + step - 1) % #sessions + 1]
    if (changed[session.id] or 0) > 0 then return am.select(session.id) end
  end
end)
