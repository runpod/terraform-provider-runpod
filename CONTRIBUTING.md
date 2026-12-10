# Contributing to terraform-provider-runpod

Thank you for your interest in contributing. This repository holds the Runpod Terraform provider,
published to the registry as [`runpod/runpod`](https://registry.terraform.io/providers/runpod/runpod/latest).

Active development is the 2.x provider in [`v2/`](v2/), built on the
[Runpod REST v2 API](https://api.runpod.io/v2/docs). The 1.x module at the repository root is frozen,
built on the retired REST v1 API, and takes no further changes or releases of any kind. Run every
task below from `v2/`.

## Reporting bugs and suggesting enhancements

Check the [open issues](https://github.com/runpod/terraform-provider-runpod/issues) first, and open a
new one if nothing matches. The issue forms ask for the provider and Terraform versions and a minimal
configuration, which is what makes a report reproducible. Terraform state and `TF_LOG` output can carry
credentials, so redact before pasting. Security vulnerabilities go to security@runpod.io instead, see
[SECURITY.md](SECURITY.md).

## Development setup

Go 1.25 or newer, Terraform 1.6 or newer, Python 3 for the coverage script, and
[Task](https://taskfile.dev) as the command runner.

```bash
git clone https://github.com/<your-username>/terraform-provider-runpod.git
cd terraform-provider-runpod/v2
cp .env.example .env    # RUNPOD_API_KEY, only the acceptance tests need it
task build              # builds into a local filesystem mirror + artifacts/dev.tfrc
```

`task build` installs the provider under `artifacts/provider-mirror` and writes a CLI config that makes
Terraform install from that mirror, so the modules in `v2/modules/` run against your build.

## Making changes

1. Fork the repository and create a branch from `main`.
2. Make your changes, with tests covering them.
3. Run the offline gate:

   ```bash
   task all   # build + test + lint + validate-tf
   ```

   `task validate-tf` is what catches the structural mistakes: `terraform fmt` and `validate` over
   `modules/` and `tests/`, the coverage check that fails when a registered resource is used by no
   module, the module README check, and the check that every module has a guide template. The
   registry docs under `docs/` are a separate CI step, see 4.

4. Regenerate the documentation when you touch a schema:

   ```bash
   task docs   # registry docs into ../docs/ and the module README tables
   ```

   `docs/` and the module READMEs are generated. Edit the schema descriptions and the templates in
   `v2/templates/`, never the generated output: CI fails when regenerating produces a diff.

5. Open a pull request against `main`, describing what changed and what breaks. CI runs the 1.x unit
   lane, golangci-lint on 2.x, the 2.x unit tests with `-race`, and the Terraform validation gates.

[CHANGELOG.md](CHANGELOG.md) is written by hand at release time, so a pull request does not add one.
Describe what changed in the pull request instead; the release commit turns that into the entry.

## Testing

Unit tests (`task test`) construct every resource and data-source schema and cover the mapping between
the API and state. They need no network access and no API key.

Acceptance tests (`task test-tf`) apply the use-case modules in `v2/tests/*.tftest.hcl` through
`terraform test` against the live API. They need `RUNPOD_API_KEY`, and they create real resources: a
Pod bills per hour while it runs and a network volume bills for allocated storage, so point
`RUNPOD_API_BASE_URL` at a non-production environment and run one file at a time with
`task test-tf TEST=<name>`. CI never runs this lane.

## Code style

`gofmt`, `terraform fmt`, and the linter set in `v2/.golangci.yaml` that the Runpod Go repositories
share. `task lint` runs the pinned version, so local findings and CI findings match. Every schema
attribute needs a description: the unit tests fail without one, and the registry docs are generated
from them.

## Releasing

A release is a merge to `main` that moves `RELEASE` in [v2/Taskfile.yml](v2/Taskfile.yml); the tag and
the published assets follow from it. Maintainers only.

1. Add the release's section to [CHANGELOG.md](CHANGELOG.md), headed `## <version> (<date>)`: what
   changed, what breaks, and whether a configuration from the previous version still plans unchanged.
2. Set `RELEASE:` in `v2/Taskfile.yml` to the same version.
3. Run `task docs` and commit the result. The module refs, the provider pins and the registry docs all
   carry the version, and CI fails when regenerating produces a diff.
4. Open a pull request with those changes and merge it once `test` is green.

[release.yml](.github/workflows/release.yml) does the rest. A merge that leaves `RELEASE` on an
already tagged version releases nothing, so an ordinary pull request cannot trigger a release. One
that stopped halfway is finished from Actions → release → Run workflow with the release's tag as the
ref, which once anything else has merged is the only ref that still resolves to it. The registry
ingests a version once, so a mistake needs the next version rather than a retag.

## Getting help

Ask in the [issue tracker](https://github.com/runpod/terraform-provider-runpod/issues) or on the
[Runpod Discord](https://discord.gg/pJ3P2DbUUq). Thank you for contributing.
