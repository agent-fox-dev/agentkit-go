# gittools

Git over one repository, as tools an agent calls: status, diff, log, show and
blame; add, restore, commit, branch, checkout, merge, reset and tag; fetch,
pull and push. Sixteen tools in all, built on [go-git](https://github.com/go-git/go-git),
so no git binary is needed and no repository hook ever runs.

The program that embeds the tools decides what they may do: which remotes
they may reach, which branches no tool may move, the token sent to the
remotes, and the name on every commit. The model never chooses any of these,
and never sees the token.

It is a separate Go module, so its dependencies are paid for only by the
programs that import it:

```bash
go get github.com/agent-fox-dev/agentkit-go/gittools
```

## Example

```go
repo, err := gittools.New("/work/repo", gittools.Options{
	Token:       token, // sent to the allowed remotes, never shown to the model
	AuthorName:  "Review Bot",
	AuthorEmail: "bot@example.com",
})
if err != nil {
	return err
}
rn, err := runner.New(runner.Toolset{Tools: repo.Tools()})
if err != nil {
	return err
}
res := rn.Call(ctx, "git_status", nil)
fmt.Println(res.Text)
```

By default the tools may use `origin`, and the branch `origin/HEAD` points to
(usually `main`) is protected: a commit, merge, reset, pull or push onto it
answers `protected_branch`.

## Read more

- [User guide: git tools](../docs/guide.md#git-tools)
- [API map: git tools](../docs/api.md#git-tools): every identifier, tool and error code
- [Configuration: `gittools.Options`](../docs/configuration.md#git-tools-gittoolsoptions)
