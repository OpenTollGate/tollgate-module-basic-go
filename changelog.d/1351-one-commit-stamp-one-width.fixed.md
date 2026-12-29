- **Every lane stamps the same commit, at one width, from one ldflags recipe.**
  `cli.GitCommit` is now the first 8 characters of HEAD (`tg_git_commit`), the
  width the ngit build of record already used as its build id; `git rev-parse
  --short` returns 7 today and more wherever the repository grows a collision,
  so the git-less lane and the git-reading lanes could disagree on the same
  commit's bytes. The ngit stage-1 lane now takes its `-ldflags` from
  `go_ldflags`/`cli_ldflags` like every other lane instead of a hand-rolled copy
  (which stamped no `GitBranch`), `scripts/build-sdk-package.sh` honours an
  exported `TG_GIT_COMMIT` instead of re-running git (which stamped `unknown` in
  a clean-root copy), and both GitHub and ngit package versions use the same
  8-char commit. Release binaries change once as a result.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
