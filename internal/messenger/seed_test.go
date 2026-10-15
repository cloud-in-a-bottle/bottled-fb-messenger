package messenger

import (
	"os"
	"testing"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/bridgetest"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/static"
)

// TestSeedDevData fills a data directory with sample chats for looking at the UI, when DEV_SEED_DIR is set:
//
//	DEV_SEED_DIR=/tmp/seed go test -tags sqlite_fts5 -run TestSeedDevData ./internal/messenger/
func TestSeedDevData(t *testing.T) {
	dir := os.Getenv("DEV_SEED_DIR")
	if dir == "" {
		t.Skip("DEV_SEED_DIR not set")
	}
	png, err := static.FS.ReadFile("apple-touch-icon.png")
	if err != nil {
		t.Fatal(err)
	}
	bridgetest.SeedDevData(t, dir, DBOwner, png)
}

func TestOptions(t *testing.T) {
	opts, err := Options()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Connector == nil || opts.SearchPeople == nil || opts.Reconnect == nil {
		t.Fatalf("incomplete options: %+v", opts)
	}
}
