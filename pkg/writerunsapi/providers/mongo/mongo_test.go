package mongo

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

func TestMongoProvider(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "mongo-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mongo-write", "MONGODB_URI"), []byte("mongodb://writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string {
		switch k {
		case "POSEIDON_RUN_CREDENTIALS_DIR":
			return dir
		case ScopeAllowlistEnv:
			return "ordersDb, usersDb"
		}
		return ""
	}
	reg := writerunsapi.NewRegistry(getenv)
	if err := reg.Register("mongo", New(getenv)); err != nil {
		t.Fatal(err)
	}
	allowed, err := reg.ParseCapabilities([]string{"mongo:write->ordersdb"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, allowed); err != nil {
		t.Fatalf("ValidateFor allowed = %v", err)
	}
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, allowed, nil)
	if err != nil || res.Env["MONGODB_URI"] != "mongodb://writer" || res.Env["POSEIDON_RUN_SCOPE_MONGO_WRITE"] != "ordersdb" {
		t.Fatalf("Resolve = %+v, %v", res, err)
	}
	denied, err := reg.ParseCapabilities([]string{"mongo:write->otherDb"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, denied); err == nil {
		t.Fatal("ValidateFor unlisted DB succeeded, want error")
	}
}
