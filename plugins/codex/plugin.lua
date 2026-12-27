-- Everything agent-manager knows about Codex.
am.cli({
  -- between OpenCode and Grok in the pickers
  order = 25,
  label = "Codex",
  command = "codex",
  icon = "\u{EC81}",
  -- 0.156.0 is the first codex that takes --no-daemon.
  minimum_version = "0.156.0",
  -- codex mints its own session id; capture it after launch and resume it
  resume_by_id_command = "codex resume {id}",
  resume_picker_command = "codex resume",
  fork_command = "codex fork {id}",
  -- fallback: resumes the most recent session in the working directory
  revive_command = "codex resume --last",
  catalog_command = "codex app-server",
  model_args = "-m {model}",
  effort_args = "-c model_reasoning_effort={effort}",
  default_status = "idle",
  activity_cutoff = "(?m)^›",
  -- a completed turn closes on a dim label ("  02:41", "  done 2:41 AM",
  -- "  Worked for 1m 5s · 02:41", "  Sep 3 at 02:41"), with the opt-in runtime
  -- metrics after it ("· Local tools: 2 calls (1.2s) • Inference: ..."); 0.159
  -- joins those parts with "•" and reads a sub-second turn as "<1s"; 0.179
  -- heads the final reply with "▸ Worked for 39s • 13:55"; releases before
  -- 0.154 drew a "─ Worked for 12s ─" or bare divider instead
  turn_end = [[(?m)^(?:─+ Worked for [\dhms. ]+─+|─+|(?:  |▸ )(?:Worked for (?:<1s|[\dhms ]+) [·•] )?(?:done )?(?:[A-Z][a-z]{2} \d{1,2}(?:, \d{4})? at )?\d{1,2}:\d{2}(?: [AP]M)?(?: [·•] (?:Local tools: |Inference: |WebSocket: |Streams?: |\d+ events received |Responses API |TTFT: |TBT: )[^\n]*)?)$]],
  -- hint rows (usage warning, tip, scroll and copy notices) sit right-aligned
  -- between the transcript and the composer; a background terminal still open
  -- after the turn adds its own row there; 0.179's summary header also sits
  -- ahead of the final reply it introduces
  chrome_line = [[^\s*─*\s*$|^\s+(?:⚠|↓|Tip: |Copied |\d+ background terminals? running · )|^▸ Worked for .*$]],
  -- a message queued during a turn is drawn under the running step, with its
  -- edit hint, until the turn picks it up; a message sent with Enter shows under
  -- "Messages to be submitted after next tool call" (or "at end of turn")
  -- instead; a narrow pane wraps the heading between any words
  chrome_block = [[^• (?:Queued(?: follow-|\s*\n\s+(?:follow-up|inputs))|Messages(?: |\s*\n\s+)to(?: |\s*\n\s+)be(?: |\s*\n\s+)submitted(?: |\s*\n\s+)(?:after(?: |\s*\n\s+)next(?: |\s*\n\s+)tool(?: |\s*\n\s+)call|at(?: |\s*\n\s+)end(?: |\s*\n\s+)of(?: |\s*\n\s+)turn))]],
  -- every message and tool call opens on a "• " bullet
  message_start = "^• ",
  -- a command's output is drawn under this glyph, on its own indented row
  tool_result = [[^\s*└ ]],
  input_placeholder = "^Ask Codex to do anything$",
  -- a submitted prompt echoes into the transcript on its own › line
  user_echo = "^› ",
  limit_line = "(?m)You've hit your usage limit",
  rules = {
    -- bottom-pane dialogs (command approval, choice prompts, first-run trust)
    -- select a numbered option and block on the user's answer. 0.163 draws a
    -- startup picker on the composer marker, so the selected row is the
    -- cutoff and the footer is "enter confirm · esc skip" or "enter continue"
    -- rather than "Press enter to confirm". "Trusting hooks..." keeps the
    -- header and drops both the number and the footer.
    { state = "waiting", pattern = [[(?m)^\s*›\s+\d+\.]] },
    { state = "waiting", pattern = [[(?m)Press enter to (confirm|continue)\b]] },
    { state = "waiting", pattern = [[(?m)enter to submit answer\b]] },
    -- the shared picker's footer names its accept and cancel keys, each with a
    -- label of the view's own ("enter select · esc back" on the model picker,
    -- "enter confirm · esc skip" on the startup hook review); the picker replaces
    -- the composer, so its footer is the last row, which the same words in a
    -- running turn's output never are
    { state = "waiting", pattern = [[(?m)^[ \t]*enter [a-z]+(?: [a-z]+)* · esc [a-z][^\n]*\s*\z]] },
    { state = "waiting", pattern = [[(?m)^[ \t]*Hooks need review\b]] },
    { state = "waiting", pattern = [[(?m)^[ \t]*enter(?:/esc)? (?:confirm|continue)\b[^\n]*\s*\z]] },
    -- A cut status row keeps its spinner or timer prefix above the composer.
    { state = "working", pattern = [[(?m)^(?:[ \t]*(?:• )?[^\n]*\([\dhms. ]+ [•·] esc to interrupt\)(?: · [^\n]*)?|[ \t]*[^\n]*\(\d[\dhms. ]*(?: [•·][^\n]*)?…|[•◦] [^\n]*…)[ \t]*\n(?:[ \t]+└[^\n]*\n(?:[ \t]{4}[^\n]*\n)*)*(?:[ \t]*\n|[ \t]+(?:⚠|↓|Tip: |Copied |\d+ background terminals? running · )[^\n]*\n|• (?:Queued(?: |\n[ \t]+)follow-up|Messages(?: |\n[ \t]+)to)\b[^\n]*\n(?:[ \t]+[^\n]*\n)*)*[ \t\n]*\z]] },
    { state = "errored", pattern = [[(?im)^\s*■.*\berror\b]] },
  },
  install = {
    unix = "curl -fsSL https://chatgpt.com/codex/install.sh | sh",
    windows = "& ([scriptblock]::Create((irm https://chatgpt.com/codex/install.ps1)))",
  },

  prepare = function(command)
    -- The shared server runs every session's MCP server and hooks under the
    -- environment of the session that started it.
    return command .. " --no-daemon"
  end,

  mcp = function(command, server)
    local prefix = "mcp_servers." .. server.name .. "."
    for _, override in ipairs({
      prefix .. "command=" .. am.to_json(server.exe),
      prefix .. 'args=["mcp"]',
      prefix .. "env_vars=[" .. am.to_json(server.session_env) .. "]",
    }) do
      command = command .. " -c " .. am.quote(override)
    end
    return command
  end,

  -- Adds session-scoped hooks for this launch only. Codex asks the user to
  -- review a hook it has not seen before and keeps their answer by the hook's
  -- content, so the handler is the same on every launch. SessionStart fires
  -- once a conversation is started or switched to, at its first prompt. Codex
  -- installed from npm runs a node launcher under the launched pid, which
  -- spawns the native binary that fires the hooks as its child in the same
  -- process group; the commands Codex runs get a group of their own.
  report = function(command, launch)
    local report = launch.report_command("session_id", { spawned = true })
    local handler = '[{hooks=[{type="command",command=' .. am.to_json(report) .. "}]}]"
    for _, event in ipairs({ "SessionStart", "UserPromptSubmit" }) do
      command = command .. " -c " .. am.quote("hooks." .. event .. "=" .. handler)
    end
    return command
  end,

  -- Every conversation is a rollout-*.jsonl file whose first line is a
  -- session_meta record carrying its id and the directory it ran in. A file
  -- older than the launch cannot be this session's.
  conversations = function(launch)
    local home = launch.env("CODEX_HOME") or launch.home() .. "/.codex"
    local cwd = am.realpath(launch.cwd)
    local found = {}
    for _, file in ipairs(am.files(home .. "/sessions", "rollout-*.jsonl", launch.since)) do
      local kind, id, dir = am.first_record(file.path, "type", "payload.session_id", "payload.cwd")
      if kind == "session_meta" and id and dir and am.realpath(dir) == cwd then
        found[#found + 1] = { id = id, time = file.time }
      end
    end
    return found
  end,

  models = function(launch)
    local call = launch.jsonrpc()
    local models, cursor = {}, nil
    repeat
      local page = call("model/list", { cursor = cursor })
      for _, model in ipairs(page.data or {}) do
        if not model.hidden then
          local efforts = {}
          for i, effort in ipairs(model.supportedReasoningEfforts or {}) do
            efforts[i] = effort.reasoningEffort
          end
          models[#models + 1] = {
            id = model.model,
            label = model.displayName,
            efforts = efforts,
            default_effort = model.defaultReasoningEffort,
            default = model.isDefault,
          }
        end
      end
      cursor = page.nextCursor
    until not cursor
    return { models = models }
  end,
})
