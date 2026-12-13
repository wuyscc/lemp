# Agent rules

Instructions for AI coding agents (and humans) working in this repo.

## Commits follow Conventional Commits

Release notes and version numbers are generated from commit subjects by
[git-cliff](https://git-cliff.org) using `cliff.toml`. A subject that does not
follow the format is dropped from the notes, so write it correctly.

```
<type>(<scope>)<!>: <summary>
```

- **type** is one of the table below. Lowercase.
- **scope** is optional: the package or area touched (`db`, `nginx`, `helper`,
  `server`, `web`, `cli`, `install`, ...). Reuse an existing scope, see
  `git log --format=%s`.
- **summary** is imperative, lowercase start, no trailing period, about 72
  characters. It becomes a bullet in the release notes, so say what changed for
  a reader, not which file you edited.
- A breaking change adds `!` after the type or scope (`feat(cli)!: ...`) and
  explains the break in the body (`BREAKING CHANGE: ...`).

| Type | Use for | In notes | Bumps |
|------|---------|----------|-------|
| `feat` | New user-visible behaviour | Features | minor |
| `fix` | Bug fix | Fixes | patch |
| `perf` | Performance improvement | Performance | patch |
| `refactor` | Restructure without behaviour change | Refactoring | patch |
| `docs` | Documentation only | Documentation | patch |
| `test` | Tests only | hidden | none |
| `ci` | Pipeline, release tooling | hidden | none |
| `build` | Makefile, dependencies | hidden | none |
| `style` | Formatting only | hidden | none |
| `chore` | Anything else that is not a change to the product | hidden | none |

Before 1.0, `feat` and breaking changes bump the minor, the rest the patch.

Rules:

- One logical change per commit, so each subject is a single honest line.
- Do not use any other type (`wip`, `install`, `merge`, ...). Merge commits are
  ignored.
- Never put a version number or `[release]` marker in a commit. Versions come
  from tags.

## Run the CI checks before committing

CI (`.github/workflows/ci.yml`) fails the release on any of these, so run them
locally first:

```sh
go vet ./... && go test ./...
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
shellcheck install.sh tests/*.sh .github/scripts/*.sh   # when shell files changed
```

For web changes also run `pnpm check && pnpm test` in `web/`.

## Releases are tags

Pushing a tag `vMAJOR.MINOR.PATCH` runs the release pipeline
(`.github/workflows/ci.yml`): checks, web build, tarballs, then a GitHub
Release whose description is `git cliff --current`.

**Do not create or push tags by hand and do not edit release notes.** In GitHub Actions, run **CI and release** on the default branch. It
computes the next version with `git cliff --bumped-version`, pushes the tag,
and publishes the release.

Preview what the next release would contain:

```sh
git cliff --bumped-version            # next tag
git cliff --unreleased --strip header # its notes
```

If the preview is wrong, the fix is a better commit subject on the next commit,
not a hand-picked tag. Never rewrite commits that are already on `main`.
