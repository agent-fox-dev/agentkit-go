// Package gittools gives an agent git over one repository, without a git
// binary: sixteen tools (status, diff, log, show and blame; add, restore,
// commit, branch, checkout, merge, reset and tag; fetch, pull and push) built
// on go-git, for a runner or an MCP server to serve.
//
// New opens a checkout and returns a Repo whose Tools a runner registers.
// The embedder decides what the tools may do: which remotes they may use,
// which branches no tool may move, the token sent to the remotes, and the
// identity on every commit and annotated tag. The model never chooses any of
// them. No hook of the repository ever runs.
//
// Every tool runs one call at a time, answers with structured Data and a
// Text the model reads, and reports a failure as a ToolResult with a code
// (not_a_repository, unknown_ref, not_found, protected_branch, ...) and a
// Detail, never as a Go error.
package gittools
