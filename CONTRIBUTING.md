# Contributing to pgscope

> **English** | [Português (Brasil)](CONTRIBUTING.pt-BR.md)

Thank you for your interest in contributing to `pgscope`! We welcome contributions that maintain high engineering standards, security guarantees, and reproducible automation.

---

## 1. Development Principles

- **Test-Driven Development (TDD)**: Every non-trivial behavior or bugfix starts with a failing automated test (RED), followed by the minimal implementation to pass (GREEN), and disciplined refactoring.
- **Simplicity & Safety (Ponytail / YAGNI)**: Favor straightforward, readable code and standard library features over unnecessary abstractions or heavy dependencies.
- **Security & Integrity**: Never hardcode secrets, passwords, or production credentials. Keep SQL injection defenses and query validation strict.

---

## 2. Branch Naming Conventions

All working branches must follow the structured category naming convention:

`<category>/<short-description>`

Allowed categories:
- `feat/`: New features or capabilities (e.g., `feat/query-pagination`)
- `fix/`: Non-critical bug fixes (e.g., `fix/pool-connection-leak`)
- `hotfix/`: Critical fixes targeting production defects immediately
- `docs/`: Documentation additions and improvements
- `test/`: Adding or improving test suites
- `ci/`: CI/CD workflow, runner, or automation script changes
- `build/`: Packaging, dependency management, or build configuration
- `perf/`: Performance optimizations
- `refactor/`: Refactoring code without altering external behavior
- `style/`: Formatting-only changes
- `chore/`: Routine maintenance tasks
- `revert/`: Reverting an earlier change

The description is lowercase kebab-case (`[a-z0-9]` words joined by `-`). Automated dependency branches created by bot tools must use `dependabot/...`.

---

## 3. Commit Message Conventions

Commit messages must strictly follow the [Conventional Commits](https://www.conventionalcommits.org/) specification:

`<type>(<optional-scope>): <description>`

Allowed types:
- `feat`: Introduces a new user-facing or API feature
- `fix`: Patches a bug
- `docs`: Documentation only changes
- `test`: Adding or modifying tests
- `ci`: CI configuration and automation scripts
- `build`: Dependency updates, build tools, packaging
- `perf`: Code change that improves performance
- `refactor`: Code change that neither fixes a bug nor adds a feature
- `style`: Formatting-only changes
- `chore`: Maintenance tasks, meta files
- `revert`: Reverts a prior commit

Breaking changes must indicate breaking impact using `!` immediately preceding the colon (e.g., `feat(api)!: remove deprecated flags`) and document the breaking change in the footer.

Pull request titles must follow the same Conventional Commits format because squash merge uses the title as the resulting commit message. The `pr-checks` CI job validates the branch name, the title and every commit subject (at most 100 characters) when a PR opens, receives new commits, reopens, or is edited. A `feat`, `fix` or breaking commit on `main` makes semantic-release publish a new version; there is no release pull request.

---

## 4. Pull Request & Merge Policy

1. **Pull Request Template**: Fill out all sections in the pull request template.
2. **Automated Verification**: Match CI's required format, lint, vulnerability, test, and build checks locally:
   ```bash
   mise run fmt-check
   mise run lint
   mise run vuln
   mise run test
   mise run build
   ```
   `mise run ci` runs all of them, exactly as the `quality` CI job does. `mise run test-integration` runs the PostgreSQL integration tests, which need Docker; CI runs them with its PG15/16/17/18 matrix, see [CI/CD](docs/ci-cd.md). A C compiler is required from stage 2 of the Go port onwards.
3. **Squash Merge Strategy**: All pull requests are integrated into `main` using **Squash and Merge**. This ensures that each feature or fix represents a clean, atomic commit with semantic history on the mainline.
4. **Code Ownership & Review**: Critical paths (`.github/workflows/`, `scripts/ci/`, `go.mod`) require approval from maintainers designated in [`.github/CODEOWNERS`](.github/CODEOWNERS).

---

## 5. Automated Dependency Updates (Dependabot)

- Dependabot is configured via [`.github/dependabot.yml`](.github/dependabot.yml) to generate weekly update pull requests for:
  - Go modules (`package-ecosystem: gomod`)
  - GitHub Actions reusable workflows and actions (`package-ecosystem: github-actions`)
  - Docker base images (`package-ecosystem: docker`)
- Automated dependency branches follow `dependabot/<ecosystem>/<package>-<version>`.
- All Dependabot pull requests require full CI test suite verification and maintainer review before merging.
