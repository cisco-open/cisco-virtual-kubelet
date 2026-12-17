# Releases and archive

Match images, chart versions and signed artifacts to the version you install.

## January 2027

[January v2027.1.0 notes](v2027.1.0.md) cover application delivery and the
worker access migration. Check the [preparation record](v2027.1.0-readiness.md)
and [public releases](https://github.com/cisco-open/cisco-virtual-kubelet/releases).
Use the published December artifacts until the January release is available.

## December 2026

**Published** on 4 December 2026 as [v2026.12.0](https://github.com/cisco-open/cisco-virtual-kubelet/releases/tag/v2026.12.0).

[December release notes](v2026.12.0.md) cover opt-in Alpha
[Catalyst AP app hosting](../configuration-ap.md), security updates and CI
reliability changes relative to published November `v2026.11.1`. Existing
November features retain their maturity. AP enrollment requires the December
`CiscoDevice` CRD, which adds `AP` to the `spec.driver` enum.
The [December preparation record](v2026.12.0-readiness.md) links to the PR
approval and lab results and tracks AP qualification and artifact verification.

[Check publication and artifacts](https://github.com/cisco-open/cisco-virtual-kubelet/releases){ .md-button .md-button--primary }
[Feature availability](../status.md){ .md-button }

## November 2026

**Published:** `v2026.11.1` was published on **30 October 2026**. The
[November release notes](v2026.11.1.md) describe the changes from October
`v2026.10.0`, the migration path and known limitations. The
[November preparation record](v2026.11.1-readiness.md) preserves the candidate-era
checks and embedded-source packaging correction; its historical wording does
not change the release's published status.

**Rejected and unpublished:** `v2026.11.0` failed exact staged-image licensing
inspection. Its tag and artifacts are immutable recovery markers; do not publish
or install that candidate. Read its [historical notes](v2026.11.0.md) and
[rejection record](v2026.11.0-readiness.md).

[Published November artifacts](https://github.com/cisco-open/cisco-virtual-kubelet/releases/tag/v2026.11.1){ .md-button }

## Published releases

The January comparison baseline is
[December v2026.12.0](https://github.com/cisco-open/cisco-virtual-kubelet/releases/tag/v2026.12.0).
[October v2026.10.0](https://github.com/cisco-open/cisco-virtual-kubelet/releases/tag/v2026.10.0)
remains available for installations using that version.
The [GitHub release list](https://github.com/cisco-open/cisco-virtual-kubelet/releases)
is the authority for publication status and available artifacts.

## Release preparation records

These pages preserve the preparation history. Candidate-era wording describes
the record at that time; it does not override the published release.

| Record | Context |
| --- | --- |
| [v2026.12.0 notes](v2026.12.0.md) | Published December baseline. |
| [v2026.12.0 preparation record](v2026.12.0-readiness.md) | December approval and test evidence. |
| [v2026.11.1 notes](v2026.11.1.md) | Scope and migration notes for the published November release. |
| [v2026.11.1 preparation record](v2026.11.1-readiness.md) | Historical pre-publication checks and embedded-source packaging correction. |
| [v2026.11.0 notes](v2026.11.0.md) | Rejected, unpublished November candidate; embedded-source bundle failed the licensing gate. |
| [v2026.11.0 preparation record](v2026.11.0-readiness.md) | Original preparation history and rejection marker. |
| [October preparation notes](v2026.10.0.md) | Planned scope and upgrade considerations for v2026.10.0. |
| [October readiness ledger](v2026.10.0-readiness.md) | Checks and evidence recorded during release preparation. |
| [v2026.9.2 notes](v2026.9.2.md) | September release notes. |
| [v2026.9.1 candidate](v2026.9.1.md) | Unpublished preparation draft. |
| [v2026.9.0 candidate](v2026.9.0.md) | Unpublished preparation draft. |

## Topology development history

The [bounded merge scope](../topology-merge-scope.md) and
[November handoff](../topology-november-handoff.md) preserve dated development
decisions and qualification evidence. The handoff records an October checkpoint;
its branch instructions and review status are historical.

Evidence applies to its recorded revision and scope. For current instructions,
use the [managed topology guide](../topology-awareness.md); for remaining work,
see the [roadmap](../topology-roadmap.md) and
[execution plan](../topology-roadmap-execution.md).
