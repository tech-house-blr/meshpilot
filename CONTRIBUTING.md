# Contributing

Thanks for helping with Mesh Pilot. Issues and pull requests are welcome.

## Before you start

Open an issue first for anything larger than a small fix, so we can agree on the approach. Security problems do not go in public issues; follow [SECURITY.md](SECURITY.md).

## Workflow

1. Fork the repository and create a short-lived branch from `main`, named `feat/<topic>`, `fix/<topic>` or `docs/<topic>`.
2. Keep the change focused. Add or update tests.
3. Add a line to `CHANGELOG.md` under **Unreleased**.
4. Run the tests: `./venv/bin/python -m pytest tests` (and `cd agent && go test ./...` if you touched the agent).
5. Open a pull request into `main` and fill in the template.

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org): `feat:`, `fix:`, `docs:`, `chore:`, `test:`, `refactor:`.

## Versioning

The project follows [Semantic Versioning](https://semver.org). The plan for each release is in [docs/ROADMAP.md](docs/ROADMAP.md), and `VERSION` holds the current version.

## Licensing

Mesh Pilot is licensed under Apache 2.0. By contributing, you agree that your contribution is licensed under the same terms.
