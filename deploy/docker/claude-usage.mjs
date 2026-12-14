// Query Claude Code subscription /usage metadata via the Claude Agent SDK without sending a prompt.
// Usage: node claude-usage.mjs [path-to-sdk.mjs]
import { pathToFileURL } from "node:url"

const sdkPath = process.argv[2] || "/usr/local/lib/node_modules/@anthropic-ai/claude-agent-sdk/sdk.mjs"
const sdk = await import(pathToFileURL(sdkPath).href)

let release
const idle = (async function* () {
  await new Promise((resolve) => {
    release = resolve
  })
})()

const q = sdk.query({
  prompt: idle,
  options: {
    settingSources: [],
    strictMcpConfig: true,
    tools: [],
    persistSession: false,
  },
})

try {
  const u = await q.usage_EXPERIMENTAL_MAY_CHANGE_DO_NOT_RELY_ON_THIS_API_YET({ skipBehaviors: true })
  process.stdout.write(
    JSON.stringify({
      subscription_type: u.subscription_type,
      rate_limits_available: u.rate_limits_available,
      rate_limits: u.rate_limits,
    })
  )
} catch (e) {
  process.stdout.write(JSON.stringify({ error: String(e?.message ?? e) }))
}

release?.()
q.close?.()
process.exit(0)
