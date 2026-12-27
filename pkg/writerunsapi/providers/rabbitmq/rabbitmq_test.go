package rabbitmq

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

func TestRabbitMQProvider(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "rabbitmq-write"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rabbitmq-write", "RABBITMQ_URL"), []byte("amqp://writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string {
		if k == "POSEIDON_RUN_CREDENTIALS_DIR" {
			return dir
		}
		return ""
	}
	reg := writerunsapi.NewRegistry(getenv)
	if err := reg.Register("rabbitmq", New(getenv)); err != nil {
		t.Fatal(err)
	}
	refs, err := reg.ParseCapabilities([]string{CapWrite})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "ada@example.com"}, refs); err != nil {
		t.Fatalf("ValidateFor = %v", err)
	}
	res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "ada@example.com", Email: "ada@example.com"}, refs, nil)
	if err != nil || res.Env["RABBITMQ_URL"] != "amqp://writer" {
		t.Fatalf("Resolve = %+v, %v", res, err)
	}
}
