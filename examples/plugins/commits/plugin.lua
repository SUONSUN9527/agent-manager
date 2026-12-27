-- The recent commits of the selected session's repo, in the preview's place.
-- To try it, copy this folder to plugins/ in the config directory, restart
-- agent-manager and press l on a session. It needs the split layout.

local directory -- whose commits are shown
local commits, files = {}, {}
local note = "select a session to see its repo's commits"
local open -- the commit whose files are listed under it

local function git(words, take)
  local asked = directory
  am.run({ "git", table.unpack(words) }, { directory = directory }, function(result)
    if asked ~= directory then return end -- another repo was picked meanwhile
    note = result.error
    if not result.error then take(result.stdout) end
  end)
end

local function load()
  if not directory then return end
  git({ "log", "-n", "100", "--format=%h%x09%cr%x09%s" }, function(text)
    commits = {}
    for id, age, subject in text:gmatch("([^\t\n]*)\t([^\t\n]*)\t([^\n]*)") do
      commits[#commits + 1] = { id = id, age = age, subject = subject }
    end
  end)
end

-- Runs when the panel opens and whenever the list changes.
local function follow()
  local session = am.selected()
  if session and session.directory ~= directory then
    directory, commits, files, open, note = session.directory, {}, {}, nil, "loading"
    load()
  end
end

local function toggle(id)
  open = id ~= open and id or nil
  if open and not files[id] then
    git({ "show", "--format=", "--name-status", id }, function(text)
      files[id] = {}
      for line in text:gmatch("[^\n]+") do files[id][#files[id] + 1] = (line:gsub("\t", "  ")) end
    end)
  end
end

local function explain(id)
  am.confirm("Start a session that explains " .. id .. "?", function()
    am.spawn({ name = "explain-" .. id, directory = directory, prompt = "Explain what commit " .. id .. " changes and why." })
  end)
end

local function view()
  local lines = {}
  if note then lines[1] = { { note, "muted" } } end
  for _, commit in ipairs(commits) do
    lines[#lines + 1] = { id = commit.id, { commit.id, "accent", 11 }, { commit.age, "muted", 16 }, commit.subject }
    if commit.id == open then
      for _, file in ipairs(files[open] or {}) do lines[#lines + 1] = { "           ", { file, "subtle" } } end
    end
  end
  return lines
end

am.panel({
  title = "Commits",
  key = "l",
  keys = {
    { "enter", "show its files", toggle },
    { "s", "explain in a session", explain },
    { "r", "reload", load },
  },
  open = follow,
  update = follow,
  view = view,
})
