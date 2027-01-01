# Draft GitHub Releases

Push a new `vX.Y.Z` tag to start the `release` workflow. It builds the tagged
source and attaches the verified files to a **draft** GitHub Release.
A maintainer reviews and publishes the draft. The workflow never publishes it.

## Who can start a draft

The workflow checks `.github/RELEASE_OWNERS` at the tip of the default branch
fetched for this run. The person who pushed the tag or started the manual run
must be on the list. For a rerun, the original actor and the person requesting
the rerun must both be on the current list. The tag cannot supply its own list.

Use one GitHub username per line, without `@`, spaces, comments, or blank lines.
Names are case-insensitive. Keep the file non-executable. A missing, empty,
or invalid file stops the job before the build.

This check applies only to this workflow. GitHub uses the workflow from the
tagged commit on a push. Protect version tags and the default branch against
unauthorized changes. Limit repository write access to people you trust to
manage releases directly through GitHub.

## Prepare a release

1. Merge the release commit into `main`. Make sure that `version` in `cmd/psi/main.go`
   matches the tag without its `v` prefix.
2. Before tagging, run the manual [local performance review](performance.md)
   from a clean normal clone or linked worktree at the release commit. Complete
   a local [release proof](release-proof.md), then run all runtime suites with
   `go tool perf -assets ... -out ...` from that same checkout and compare with an
   explicitly accepted report from the same host. Repeat suspicious changes
   and review manually. A first reference is not a regression pass. Never run
   performance benchmarks in CI or release workflows.
3. Push one new version tag for that commit. For example, if `HEAD` is the
   release commit for version `1.2.3`:

   ```sh
   git tag -a v1.2.3 -m 'psi 1.2.3'
   git push origin refs/tags/v1.2.3
   ```

4. Check **Actions > release**. Do not start a second run for the same tag.
5. Open the draft in **Releases**. Review the notes, assets, checksums,
   license notices, and [distribution limits](release-proof.md#distribution-limits)
   before you publish. Use the published production archive and its checksum
   for Homebrew. Select the archive without the `_debug` suffix.

Branch pushes, prerelease tags such as `v1.2.3-rc1`, and tag updates or
deletions do not start a draft build. Do not move or reuse release tags.
GitHub reads the push workflow from the tagged commit. For an older commit
without this trigger, use the manual procedure below.

## What the workflow checks

After the owner check, the job verifies that the tagged commit belongs to
the default branch history. It reads the proof scripts from the same commit
that it used for the history check: the fetched branch tip for a push, or the
commit selected at dispatch for a manual run. On a push, the job also checks
the tag against the push event. It then checks out the tagged source and
selects the Go toolchain from that source's `go.mod`. The scripts check the
source version and verify the packages. For tags that predate the move to
`cmd/psi`, the proof uses the root command and checks its package path.

The job has `contents: write`, but only its final step gets `GH_TOKEN`.
That step checks `SHA256SUMS` against the digest recorded by the proof step,
then checks the assets and tag identity. It refuses an existing draft or
release and attaches only the verified files and `SHA256SUMS` to a new draft.
The separate [release proof](release-proof.md) workflow remains manual and
read-only. It never creates a draft or uploads assets.

## If a run fails or does not start

Check **Actions** and **Releases** before you retry. A lost connection does
not mean the request failed. A build or verification failure leaves no draft.
An upload failure can leave a partial draft. A maintainer must resolve it
first. The workflow does not overwrite or delete an existing release.

If no run is active and no draft or release exists, use the GitHub CLI as a
listed release owner:

```sh
bash scripts/select-release.sh
```

Select a pushed tag to start the workflow on the default branch, or **Cancel**
to exit. Alternatively, open **Actions > release > Run workflow**, keep the
default branch, and enter the tag.
