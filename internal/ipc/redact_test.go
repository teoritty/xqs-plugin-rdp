package ipc_test

import (
	"strings"
	"testing"

	"xqs-plugin-rdp/internal/ipc"
)

func TestRedactHidesSecretFields(t *testing.T) {
	in := map[string]any{
		"username": "admin",
		"password": "hunter2",
		"domain":   "CORP",
	}
	out := ipc.Redact(in)
	if out["password"] == "hunter2" {
		t.Fatal("пароль попал в лог")
	}
	if out["username"] != "admin" {
		t.Fatal("username не секрет, его резать не надо")
	}
	// The secret list enumerates what to cut, not what to pass through: an
	// unfamiliar key must reach the log as is, otherwise there would be nothing
	// to diagnose a new method with.
	if out["domain"] != "CORP" {
		t.Fatalf("domain = %v, он не секрет", out["domain"])
	}
}

// The password length is not logged either: it narrows a brute-force search.
func TestRedactDoesNotLeakSecretLength(t *testing.T) {
	short := ipc.Redact(map[string]any{"password": "a"})
	long := ipc.Redact(map[string]any{"password": strings.Repeat("a", 64)})
	if short["password"] != long["password"] {
		t.Fatalf("маска зависит от длины: %v vs %v", short["password"], long["password"])
	}
}

func TestRedactIsCaseInsensitive(t *testing.T) {
	out := ipc.Redact(map[string]any{"Password": "hunter2", "PASSWORD": "hunter2", "pAsSwOrD": "hunter2"})
	for k, v := range out {
		if v == "hunter2" {
			t.Fatalf("ключ %q не срезан", k)
		}
	}
}

func TestRedactDoesNotMutateInput(t *testing.T) {
	in := map[string]any{"password": "hunter2"}
	_ = ipc.Redact(in)
	if in["password"] != "hunter2" {
		t.Fatal("Redact изменил исходную карту — вызывающий код мог рассчитывать на неё")
	}
}

// A secret hidden in a nested map (fields from session.connect, for example)
// must be cut just the same: a flat walk would only catch the top level, and
// that is exactly where the password will not be.
func TestRedactDescendsIntoNestedMaps(t *testing.T) {
	in := map[string]any{
		"sessionId": "s-1",
		"fields": map[string]any{
			"username": "admin",
			"password": "hunter2",
		},
	}
	out := ipc.Redact(in)
	nested, ok := out["fields"].(map[string]any)
	if !ok {
		t.Fatalf("fields имеет тип %T, ожидалась карта", out["fields"])
	}
	if nested["password"] == "hunter2" {
		t.Fatal("пароль во вложенной карте не срезан")
	}
	if nested["username"] != "admin" {
		t.Fatal("username во вложенной карте срезан напрасно")
	}
	// The input is still intact.
	if in["fields"].(map[string]any)["password"] != "hunter2" {
		t.Fatal("Redact изменил вложенную карту входа")
	}
}

func TestRedactHandlesNil(t *testing.T) {
	if got := ipc.Redact(nil); len(got) != 0 {
		t.Fatalf("Redact(nil) = %v", got)
	}
}
