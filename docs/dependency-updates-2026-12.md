# Dependency updates, December 2026

## Claude Agent SDK 0.3.284 → 0.3.354 (Claude Code 2.1.284 → 2.1.354)

`workers/claude` pins `@anthropic-ai/claude-agent-sdk` 0.3.354 exactly; its platform packages bring Claude Code
2.1.354, which node packages install from `claude-code/claude.lock` (generated from `package-lock.json` by
`scripts/package-node.sh`). The driver accepts only this pair (`SupportedSDK`, `SupportedClaudeCode`), so a node
reports `claude.version` until it runs a package built from this commit; Core's node updates handle that.

Why: 2.1.284 (Nov 2026) predates newer models such as `claude-opus-5-6`. The driver already passes a model's full
id through, so agents could select it before, but the aliases and the per-model defaults (context window, effort)
come from the Claude Code build.

The recorded streams in `internal/driver/claude/testdata` are synthetic (shaped on the SDK types); only the
`claude_code_version` of their init messages changed. No live smoke was run for this bump.

Verified: `npm run build && npm test` in `workers/claude`, `go test ./internal/driver/claude/... ./internal/node/...
./internal/storage/...`.
