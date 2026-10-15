default: test

# Every Go build needs FTS5 compiled into sqlite (for message search).
export GOFLAGS := "-tags=sqlite_fts5"

# Install dependencies, pre-commit hooks, and the playwright chromium browser.
setup:
    go mod download
    uv sync
    uv run pre-commit install
    uv run playwright install chromium

# Run the app locally on http://localhost:8080, with its data in ./dev-data.
run:
    mkdir -p dev-data/data dev-data/temp dev-data/sqlite
    OPENHOST_APP_DATA_DIR=dev-data/data OPENHOST_APP_TEMP_DIR=dev-data/temp OPENHOST_SQLITE_MAIN=dev-data/sqlite/main.db \
        OPENHOST_SQLITE_BRIDGE=dev-data/sqlite/bridge.db go run ./cmd/bottled-fb-messenger

# Fill ./dev-data with sample chats, to look at the UI without a Messenger account.
seed:
    rm -rf dev-data
    DEV_SEED_DIR="$PWD/dev-data" go test -count=1 -run TestSeedDevData ./internal/messenger/

# Run the Go tests, then the container tests (which need podman).
test: test-go
    uv run pytest -x

test-go:
    go test ./...

# Format, lint, and vet (same checks as the pre-commit hooks).
check:
    gofmt -w cmd internal
    go vet ./...
    uv run ruff check --fix .
    uv run ruff format .

# Replace core/ with bottled-bridge-core at ref (a commit, branch or tag; it must be pushed). The core repo is private
# and the container build has no GitHub credentials, so the app carries a copy rather than downloading the module.
sync-core ref="main":
    #!/usr/bin/env bash
    set -euo pipefail
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    git clone -q https://github.com/cloud-in-a-bottle/bottled-bridge-core "$tmp/repo"
    git -C "$tmp/repo" checkout -q "{{ref}}"
    rm -rf core
    mkdir core
    git -C "$tmp/repo" archive HEAD | tar -x -C core
    git -C "$tmp/repo" rev-parse HEAD > core/COMMIT
    # The version go.mod requires, as `go get` would name the commit, so dropping the replace later is a one-line change.
    ts=$(TZ=UTC git -C "$tmp/repo" log -1 --format=%cd --date=format-local:%Y%m%d%H%M%S)
    go mod edit -require="github.com/cloud-in-a-bottle/bottled-bridge-core@v0.0.0-$ts-$(cut -c1-12 core/COMMIT)"
    go mod tidy
    echo "core/ is bottled-bridge-core $(cat core/COMMIT)"

# Build the container image.
build:
    podman build -t bottled-fb-messenger .
