# Draft GitHub Releases

Push a new `vX.Y.Z` tag to start the `release` workflow. It builds the tagged
source and attaches the verified files to a **draft** GitHub Release.
A maintainer reviews and publishes the draft. The workflow never publishes it.

## Prepare a release

1. Merge the release commit into `main`. Make sure that `version` in `main.go`
   matches the tag without its `v` prefix.
2. Push one new version tag for that commit. For example, if `HEAD` is the
   release commit for version `1.2.3`:

   ```sh
   git tag -a v1.2.3 -m 'psi 1.2.3'
   git push origin refs/tags/v1.2.3
   ```

3. Check **Actions > release**. Do not start a second run for the same tag.
4. Open the draft in **Releases**. Review the notes, assets, checksums,
   license notices, and [distribution limits](release-proof.md#distribution-limits)
   before you publish. Use the published archive and its checksum for Homebrew.

Branch pushes, prerelease tags such as `v1.2.3-rc1`, and tag updates or
deletions do not start a draft build. Do not move or reuse release tags.
GitHub reads the push workflow from the tagged commit. For an older commit
without this trigger, use the manual procedure below.

## What the workflow checks

The job first checks out the default branch. For a manual run it uses the
default branch commit selected at dispatch. It verifies that the tag points
to a commit in that history. On a push it also checks the tag against the
push event. It keeps the proof scripts from the default branch, then checks
out the tagged source and selects the Go toolchain from that source's `go.mod`.
The scripts check the source version and verify the packages.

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
repository maintainer:

```sh
bash scripts/select-release.sh
```

Select a pushed tag to start the workflow on the default branch, or **Cancel**
to exit. Alternatively, open **Actions > release > Run workflow**, keep the
default branch, and enter the tag.
