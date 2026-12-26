# Draft GitHub Releases

The manual `release` workflow builds a pushed tag and attaches the verified
assets to a **draft** GitHub Release. It does not push a tag, publish the draft,
or upload public Actions artifacts. The separate [release proof](release-proof.md)
workflow does not use release write permissions and does not create a draft.

## Select the tag

1. After the release workflow is on `main`, prepare a release commit on `main`
   whose `version` in `main.go` matches the intended `vX.Y.Z` tag. Push the tag
   before you run the workflow. Do not move or reuse a release tag.
2. With the GitHub CLI signed in as a repository maintainer, run:

   ```sh
   bash scripts/select-release.sh
   ```

   The picker lists pushed `vX.Y.Z` tags from GitHub. Selecting a tag starts the
   workflow on the default branch. Select **Cancel** to leave without starting it.
   In the web UI, choose a tag from the repository's **Tags** page, then open
   **Actions > release > Run workflow**, keep the default branch, and enter the tag.
3. Check the run result before you open the draft in **Releases**. Review the
   assets and checksums, license notices, and distribution requirements before
   publishing. Use the published archive and its checksum when you prepare a
   Homebrew formula.

The workflow checks that the selected tag exists and points to a commit in
the default branch history. It builds the tagged source with the Go toolchain
from that source's `go.mod`. The proof scripts come from the default branch
commit selected at dispatch, not from the tag. They check the source version
and verify the packages.

The job has `contents: write`, but only its final step gets `GH_TOKEN`.
That step checks `SHA256SUMS` against the digest recorded by the proof step,
then checks the assets and tag identity. It refuses an existing draft or
release and attaches only the verified files and `SHA256SUMS` to a new draft.

## If a run fails

If the picker loses its connection during dispatch, check **Actions** for a
run before you try again. A failed response does not mean the request failed.

If the build or verification fails, the workflow does not create a draft. If
an upload fails after draft creation, a partial draft may remain. Check
**Releases** before retrying. The workflow does not overwrite, delete, or
publish an existing draft. A maintainer must resolve any partial draft first.
