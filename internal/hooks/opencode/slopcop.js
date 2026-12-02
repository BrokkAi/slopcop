// SlopCop's OpenCode plugin, written by `slopcop init` and removed by
// `slopcop init --remove-hooks`. Edits to this file are replaced on the next
// `slopcop init`. slopcop-opencode-plugin
//
// It hands OpenCode's events to slopcop and does what slopcop answers:
// - When a session goes idle, `slopcop hook opencode` checks what it wrote.
//   Findings to fix go back to the agent as a new prompt; anything else to
//   say goes to the user as a toast.
// - Before a shell command or a GitHub MCP tool that pushes runs,
//   `slopcop gate --hook opencode` judges it, and exit 2 blocks the tool.
// - The agent's shell commands get OPENCODE_SESSION_ID, so a check the agent
//   runs records which models made the session's edits.
import { spawn } from "node:child_process"

// run passes payload to slopcop on stdin. A slopcop that cannot be run, or
// fails, answers nothing and blocks nothing.
function run(args, payload, cwd) {
  return new Promise((resolve) => {
    let stdout = ""
    let stderr = ""
    let child
    try {
      child = spawn("slopcop", args, { cwd, stdio: ["pipe", "pipe", "pipe"], windowsHide: true })
    } catch (error) {
      resolve({ code: -1, stdout, stderr: String(error) })
      return
    }
    child.stdout.on("data", (data) => (stdout += data))
    child.stderr.on("data", (data) => (stderr += data))
    child.on("error", (error) => resolve({ code: -1, stdout, stderr: String(error) }))
    child.on("close", (code) => resolve({ code, stdout, stderr }))
    child.stdin.on("error", () => {})
    child.stdin.end(JSON.stringify(payload))
  })
}

// parseAnswer reads the Stop hook's answer. Output that is not one, as from a
// slopcop too old to know OpenCode, is no answer: nothing to do.
function parseAnswer(stdout) {
  try {
    const answer = JSON.parse(stdout)
    return answer && typeof answer === "object" ? answer : {}
  } catch (error) {
    return {}
  }
}

// readTurn reads how the session's last turn ended. turn is the agent, model
// and variant of its last user message: a prompt without them would take
// OpenCode's defaults, so the fix turn would run as another agent or model
// than the one being held. aborted says the user cancelled the turn, which
// OpenCode also reports as the session going idle. last is the newest
// message's id, which tells whether the session moved on.
async function readTurn(client, id) {
  try {
    const { data } = await client.session.messages({ path: { id } })
    const infos = (data ?? []).map((message) => message.info).filter(Boolean)
    const assistant = infos.filter((info) => info.role === "assistant").pop()
    const user = infos.filter((info) => info.role === "user").pop()
    const turn = {}
    if (user?.agent) turn.agent = user.agent
    if (user?.model?.providerID && user?.model?.modelID) {
      turn.model = { providerID: user.model.providerID, modelID: user.model.modelID }
    }
    const variant = user?.model?.variant ?? user?.variant
    if (variant) turn.variant = variant
    const aborted = assistant?.error?.name === "MessageAbortedError"
    return { turn, aborted, last: infos.at(-1)?.id ?? "" }
  } catch (error) {
    // Without the session's messages, OpenCode's defaults are the best
    // there is.
    return { turn: {}, aborted: false, last: "" }
  }
}

// toast shows the user a message from slopcop. A client without a TUI to
// show it in drops it.
function toast(client, message) {
  return client.tui
    .showToast({ body: { title: "SlopCop", message, variant: "warning", duration: 15000 } })
    .catch(() => undefined)
}

// Tools the push gate judges: OpenCode's shell, and GitHub MCP tools, under
// any server name, that open a pull request or push files.
const gated = /^(bash|[A-Za-z0-9_-]+_(create_pull_request|push_files))$/

export const SlopCop = async ({ client, directory }) => {
  // Sessions whose last stop slopcop held, so the next is a held agent's.
  const held = new Set()
  // Sessions whose check is still running.
  const running = new Set()
  // Sessions that stopped again while their check ran.
  const again = new Set()
  // stop runs the Stop hook for the session that went idle.
  const stop = async (id) => {
    const before = await readTurn(client, id)
    // A cancelled turn is the user stopping the agent: no check holds it,
    // as no Stop hook runs when Claude Code is interrupted.
    if (before.aborted) {
      held.delete(id)
      return
    }
    const payload = { hook_event_name: "Stop", session_id: id, cwd: directory, stop_hook_active: held.delete(id) }
    const { stdout } = await run(["hook", "opencode"], payload, directory)
    const answer = parseAnswer(stdout)
    if (answer.systemMessage) await toast(client, answer.systemMessage)
    if (answer.decision === "block" && answer.reason) {
      // The check can take minutes. A session the user cancelled or moved
      // on in meanwhile is not resumed; the findings go to the user.
      const after = await readTurn(client, id)
      // A prompt OpenCode refuses, which its client answers with an error
      // rather than a rejection, hands the findings to the user instead:
      // slopcop has recorded them as handed and will not hold for them again.
      let sent = false
      if (!after.aborted && after.last === before.last) {
        held.add(id)
        const body = { ...before.turn, parts: [{ type: "text", text: answer.reason }] }
        sent = await client.session.promptAsync({ path: { id }, body }).then(
          (result) => !result?.error,
          () => false,
        )
        if (!sent) held.delete(id)
      }
      if (!sent) await toast(client, answer.reason)
    }
  }
  return {
    "shell.env": async (input, output) => {
      if (input.sessionID && !output.env.OPENCODE_SESSION_ID) {
        output.env.OPENCODE_SESSION_ID = input.sessionID
      }
    },
    event: async ({ event }) => {
      if (event.type !== "session.idle") return
      const id = event.properties?.sessionID
      if (!id) return
      // A stop while the session's check runs is checked once that one is
      // done, so the newer turn's edits are not left unchecked.
      if (running.has(id)) {
        again.add(id)
        return
      }
      running.add(id)
      try {
        do {
          again.delete(id)
          await stop(id)
        } while (again.has(id))
      } finally {
        running.delete(id)
      }
    },
    "tool.execute.before": async (input, output) => {
      if (!gated.test(input.tool)) return
      const payload = { cwd: directory, tool_name: input.tool, tool_input: output.args ?? {} }
      const { code, stderr } = await run(["gate", "--hook", "opencode"], payload, directory)
      if (code === 2) throw new Error(stderr.trim() || "slopcop: push blocked")
    },
  }
}
