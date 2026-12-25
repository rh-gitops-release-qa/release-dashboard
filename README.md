# Release evidence dashboard

Local, read-only Go prototype. Use the version picker to inspect one z-stream through a selected RC. Its suite attempts stay attached to the RC that produced them. Compare adjacent RCs, or compare an older tested RC directly to the selected RC. Missing evidence is not a pass, failure, or proof that testing was skipped.

## Run

Requires Go 1.22+ and Git. From this directory:

```sh
go test ./...
go run . -release-repo ../release -manifest examples/builds.json -port 8081
```

Open http://127.0.0.1:8081/. Without `-manifest` the application runs the explicitly labeled synthetic demo instead. It binds loopback by default and has no authentication of its own: never expose it without a login proxy in front.

### Deployed behind a login proxy

The hub deployment (hive-ops `components/release-dashboard`) runs it next to OpenShift's oauth-proxy, which admits only members of the rh-gitops-release-qa GitHub org. The dashboard stays on the pod's loopback; `-allow-host <route hostname>` lets it accept the Host header the proxy forwards, and any other Host is still refused. `-listen` binds another address and refuses to start without `-allow-host`.

`-reload 5m` re-reads `-manifest` and `-results` on that interval and swaps in the new snapshot whole; a failed reload is logged and the previous snapshot keeps serving. The deployment keeps `results.jsonl` fresh with a git-sync sidecar.

The image is built by `.github/workflows/image.yaml` (`Dockerfile`): built on every PR, pushed from `main` to `ghcr.io/rh-gitops-release-qa/release-dashboard`.

`examples/builds.json` pins **public release metadata**, not test outcomes. Its 1.21.1 and 1.21.2 revisions come from `git log --first-parent origin/release-1.21` in the release repo. We chose the `chore(bundle): latest bundle updates for v…` commit rather than the earlier build-number bump. For 1.21.2-3 the checkout has a BUILD bump but no corresponding bundle update; `readCSV: false` intentionally leaves image digests unknown. Every pin must resolve locally and its BUILD must match the requested RC. No checkout, fetch or cluster access occurs.

## Optional suite results

Pass `-results /private/path/to/results.jsonl` at startup to read an authorized local copy of `catalog-results` in memory. Do not copy private results into this project. No file is downloaded, modified or served. Imports are snapshots; restart to reload. Only `gitops-z-stream` rows count. Exact run mappings or anchored `rc-X-Y-Z-N-` names identify the *intended* build; neither proves which catalog digest was installed. Unmatched rows are counted and not attached. An optional `runs` object on a build supplies verified legacy-run mappings, e.g. `"runs":{"example-run":{"ocp":"4.18","profile":"fips","cluster":"hive"}}`. Only add mappings after checking the Snapshot or launcher evidence. Configuration absent from both row and mapping stays unknown. A CSV mismatch is flagged; a matching CSV does not establish an RC suffix.

## How to read the component view

Source refs and commits come from the pinned config.yaml. A source ref is not necessarily a resolved version. Image pins come from the pinned bundle CSV's `spec.relatedImages`. Image-only entries are kept separate unless the configuration identifies a corresponding source unambiguously. Missing digests on one side are not proof of a rebuild. This view compares declared build inputs and CSV pins; it does not attest the image installed on the test cluster. Verified versions, Go toolchains and base images can be supplied with the manifest; no toolchain is inferred from a tag.

## Not yet connected

No live polling, SQLite history, automated shipped-build discovery, private bundle recovery or first-failure events yet. For live events, the publisher should emit build/catalog identity, run, suite, test, attempt, cluster/config, timestamp and provisional/final status to a durable private sink as failures occur. No kubeconfig, raw artifact bundle or cluster credentials belong in an event.

### Results without a release manifest

`go run . -results ../catalog-results/results.jsonl -port 8082` discovers **intended** builds from fully delimited build-addressed run names (`rc`, or historical `nightly`, `gitops`, `hub2b` and `sno-ginkgo` names with explicit OCP suffixes). Only release suite rows are imported. Rows recording only a version are not assigned to an RC. No component pins are fabricated. With `-manifest`, imports remain restricted to its loaded builds.

### Scenario filters and failure baselines

Test evidence supports combinable URL filters: `ocp`, `cluster`, `installation`, `arch`, `fips`. Unknown is selectable, not false. Explicit nightly launcher patterns can supply **requested**, not observed, install/FIPS settings. A failed attempt shows published JUnit counts or identifies named failures/counts not reported. Counters and names describe reports, not release verdicts. A prior result disappearing from the failure list does not prove the test passed.

Compare with the latest eligible attempt from the previous **loaded** RC and the exact, QA-confirmed previous shipped build. Configure `shippedBaseline` on a manifest build, or use repeatable `-shipped <current-version>=<previous-shipped-build>` with results-only imports. Both sides must have matching installed CSV versions for their respective builds. No greatest-RC or floating-tag guess is made. When only suite, OCP and requested configuration line up and cluster type or architecture is absent, comparisons are explicitly partial; mismatched scenario values are not compared.

Each scenario axis accepts multiple label chips (for example `?ocp=4.18&ocp=4.22&cluster=hive`). Values within one axis are alternatives; different axes intersect. No checked values on an axis means unrestricted.

### New, recurring and known failures

Pass `-known-failures /path/to/catalog-results/known-failures.yaml` to sort failures. It is the list the test pipeline reads, matched by the same rules, and it is re-read on every `-reload`. Without the flag nothing is sorted.

- **Known:** an entry in the list explains it. Known failures still fail the run; only the page is quieter.
- **Seen before, unexplained:** no entry, but the same test failed in an earlier loaded build, of any version. The page names those builds.
- **New:** no entry, and in no earlier loaded build. That is not proof of a regression: the test may be new, or may not have run before.
- **Without test names:** the suite failed but published no names, so there is nothing to look up or compare.

An entry's `expires` date is compared with the day a run finished, so old runs keep their explanation when an entry expires. Adding an entry also explains earlier runs. An entry that cannot be read explains nothing, and the page says which line is wrong.

### Task log evidence

**View log evidence** opens a separate page for a recorded suite attempt. It fetches the single ORAS layer through Quay's OCI API on demand, using anonymous read access. The browser receives a bounded projection of suite events and JUnit/result counters, not the bundle, arbitrary log text or archive paths. The reader skips non-allowlisted files, checks the compressed blob digest, and limits size, duration and simultaneous reads. A missing or expired tag is distinct from a run with no supported log evidence.

### Reading and linking log text

Use **Read log** on an attempt for a scrollable source-line viewer. Find is case-insensitive, literal and local to the page; Enter/Shift+Enter navigate matches. Click or copy a gutter link to share a source line on the same private dashboard. Links include the verified archive digest: if the mutable Quay tag changes, the reader does not substitute a different line. Dashboard URLs bound to localhost aren't accessible to colleagues unless they have the same data and local service.

Legacy archives are **not safe raw transcripts**. The legacy reader displays exact whole lines matching narrowly defined safe formats (terminal colors removed); other lines keep their original numbering in withheld ranges. Find searches displayed text only. For full-text access, a publisher or reviewer must first produce a **sanitized private export** of the suite log with secrets removed and line breaks preserved. Never put an extracted legacy bundle, unreviewed stdout, kubeconfig or env dump into the export directory.

To enable reviewed text, pass `-reviewed-logs /private/reviewed/manifest.json`. The manifest maps the 64-hex attempt ID from `/logs/<id>` to the SHA-256 of `/private/reviewed/<id>.txt`; both must be lowercase hex. Opting in explicitly trusts these files as approved for display. The reader checks the digest, regular-file type and UTF-8, enforces 2 MiB / 15k-line limits, and escapes HTML. A changed file is not displayed under an existing line link. No private export is needed to use the restricted legacy reader.

**Default local Read log mode:** streams the exact suite log from a verified archive, walks every physical line and uses a stateful credential scrubber before rendering or searching. Ordinary output no longer has to match the producer-message allowlist. PEM, credentials, suspicious opaque strings and ambiguous structured/multiline output are masked; adjacent redactions retain a numbered range. Limits on archive sizes, individual lines, and rendered rows still apply. `src=scrubbed` permalinks are digest-pinned; older `src=archive` links retain the conservative allowlist view with a link to the new reader. `src=reviewed` still requires a pinned approved export. The scrubber is defense in depth for private QA use, not certification that arbitrary stdout is safe to publish. Do not expose this unauthenticated service publicly; use approved exports for sharing. No suite text is cached on disk by the application.

## Clusters

`/clusters` (with `-clusters`, in the hub deployment) lists the hub's Hive pools, every ClusterClaim with who holds it, and the HyperShift slots the release-test pipeline leases. It reads the hub API as the pod's own service account.

With `-trust-forwarded-user` the signed-in user (oauth-proxy's `X-Forwarded-User`) can claim a cluster from a pool for 2, 4 or 8 hours, at most two at a time, and release claims they made here. A claim names that user in `spec.subjects`, so Hive gives them, and only them, read access to the cluster's kubeconfig. The page shows the `oc extract` command for it; the dashboard never reads cluster credentials. Writes need a same-origin `Origin` header. The hub's admission policy (hive-ops `components/release-dashboard`) independently limits the service account to claims carrying the dashboard's labels, one user subject and a lifetime of at most 8h. Hosted slots are read-only.

**Installs in progress.** Pools of size 0 install a cluster per claim, and Hive only attaches the claim once the install finishes. `/clusters` lists the clusters being installed, and `/clusters/install?namespace=<cluster>` shows the install's stage, attempt, a milestone timeline and the latest installer messages, refreshing every 30s. Only `info`, `warning` and `error` lines of the provision pod's `installer` container are shown. Any line that names a credential, carries a cloud key, JWT, PEM block, URL credential, padded base64 or a long opaque token is withheld and counted; the installer's final kubeadmin password line never appears. Only namespaces holding a pool ClusterDeployment are served.

## Test traceability page

`/traceability` shows every documented OpenShift GitOps feature, grouped by product area, with the tests that exercise it, whether they run in the release pipeline, how strongly they check it, and the Jira ticket for each gap. It is behind the same login as the rest of the dashboard.

**Data.** With `-traceability-data=<file>` the page is filled in from that JSON file on each request and picks up a new file without a restart. The deployment points it at `traceability/data.json` in the catalog-results checkout git-sync keeps current, so updating the page is a commit there, not a new image. Without the flag it serves `traceability.html`, a snapshot embedded in the binary (for local runs).

Rebuild both with `OUT_DATA=<file> tools/traceability/build.sh <matrix-dir>`, where `<matrix-dir>` holds `matrix.csv`, `test_inventory.csv` and `gaps_ranked.csv` from the feature-to-test matrix: it writes the snapshot here and the data file to `<file>`, which goes to catalog-results. The product-area grouping is `tools/traceability/grouping.py`; the build fails to place any in-scope feature it doesn't list, so add new features there. `gaps-triage.csv` maps each ranked gap to its Jira ticket, and `jira.json` holds the ticket summaries. Making the rebuild run per release is GITOPS-12358.

**Comments.** With `-traceability-comments=<sqlite file>` (needs `-traceability-data`), anyone signed in can comment on a feature: a missing feature, a wrong mapping, a test we overlooked. Comments are kept in that SQLite file, not in Git, attributed to the user from `X-Forwarded-User` (so `-trust-forwarded-user` is needed behind the proxy; a local run comments as `local`). The page shows a count on each feature, a thread in its details, a "Has comments" filter and a list of open comments. The author, or a user named with `-traceability-admin` (repeatable), can mark a comment handled.

Writes accept only JSON bodies and refuse requests whose `Origin` is not the dashboard or whose `Sec-Fetch-Site` is not `same-origin`, so another site cannot post as a signed-in user. Comment text is limited to 4,000 characters and always rendered as text.
