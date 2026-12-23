// Command xqs-rdp-vendor lays the IronRDP web client out into
// ui/vendor/ironrdp.
//
// It exists because of a single edit that has to be made in someone else's
// code, and that is exactly why it is a tool and not a README instruction:
// the edit must reproduce identically at every update, not from memory.
//
// # The edit and its reason
//
// In the npm package the WebAssembly module is baked into the JS as one
// line, `data:application/wasm;base64,…`, which the loader pulls through
// fetch(). The CSP of the core's embed routes is `connect-src 'self'`, and
// `data:` is not part of it: the request is blocked, init() fails with
// "Failed to fetch", and the page never even reaches opening the tunnel.
// Verified live.
//
// So the base64 is unpacked into a separate .wasm next to the module, and
// the line is replaced with `new URL("./…wasm", import.meta.url)`. The
// request becomes same-origin and passes; the wasm-bindgen loader accepts a
// URL exactly where it accepted a string, so behavior does not change. Go
// serves .wasm as application/wasm, so the fast path
// instantiateStreaming works.
//
// As a side effect the bundle slimmed down: base64 weighs a third more than
// the binary data.
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	dataURIPrefix = "data:application/wasm;base64,"
	wasmFileName  = "iron-remote-desktop-rdp.wasm"
	replacement   = `new URL("./` + wasmFileName + `", import.meta.url)`
)

type source struct {
	pkg  string // the package directory in node_modules
	js   string // the JS file name
	dts  string // what to call the .d.ts in the output
	wasm bool   // whether to unpack the embedded WebAssembly
}

var sources = []source{
	{pkg: "iron-remote-desktop", js: "iron-remote-desktop.js", dts: "iron-remote-desktop.d.ts"},
	{pkg: "iron-remote-desktop-rdp", js: "iron-remote-desktop-rdp.js", dts: "iron-remote-desktop-rdp.d.ts", wasm: true},
}

func main() {
	modules := flag.String("modules", "spike/web/node_modules/@devolutions", "каталог с распакованными npm-пакетами")
	out := flag.String("out", "ui/vendor/ironrdp", "куда положить бандл")
	flag.Parse()

	if err := run(*modules, *out); err != nil {
		log.Fatal(err)
	}
}

func run(modules, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for _, s := range sources {
		if err := vendorOne(modules, out, s); err != nil {
			return fmt.Errorf("%s: %w", s.pkg, err)
		}
	}
	return writeChecksums(out)
}

func vendorOne(modules, out string, s source) error {
	src := filepath.Join(modules, s.pkg)

	if err := copyFile(filepath.Join(src, "index.d.ts"), filepath.Join(out, s.dts)); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(src, s.js))
	if err != nil {
		return err
	}
	if !s.wasm {
		return os.WriteFile(filepath.Join(out, s.js), raw, 0o644)
	}

	patched, wasm, err := extractWasm(string(raw))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, wasmFileName), wasm, 0o644); err != nil {
		return err
	}
	fmt.Printf("%-36s %6.1f МБ WebAssembly вынесено отдельно\n", wasmFileName, float64(len(wasm))/(1<<20))
	return os.WriteFile(filepath.Join(out, s.js), []byte(patched), 0o644)
}

// extractWasm finds the string literal holding a data-URI, decodes it and
// replaces the literal itself with a file reference.
//
// The literal itself is what we look for, not "const kA = …": the variable
// name is minified and changes from build to build, the data-URI prefix does
// not.
func extractWasm(js string) (string, []byte, error) {
	start := strings.Index(js, dataURIPrefix)
	if start < 0 {
		return "", nil, fmt.Errorf("data-URI с WebAssembly не найден — возможно, апстрим перестал его встраивать; тогда эта правка больше не нужна")
	}
	// The literal begins with a quote immediately before the prefix.
	quote := start - 1
	if quote < 0 || (js[quote] != '"' && js[quote] != '\'') {
		return "", nil, fmt.Errorf("перед data-URI нет открывающей кавычки — форма модуля изменилась, правку надо пересмотреть")
	}
	end := strings.IndexByte(js[start:], js[quote])
	if end < 0 {
		return "", nil, fmt.Errorf("литерал с data-URI не закрыт")
	}
	end += start

	b64 := js[start+len(dataURIPrefix) : end]
	wasm, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", nil, fmt.Errorf("декодирование base64: %w", err)
	}
	// Check that we got an actual WebAssembly module and not something
	// similar: silently writing junk into the .wasm defers the error until
	// the browser.
	if len(wasm) < 4 || string(wasm[:4]) != "\x00asm" {
		return "", nil, fmt.Errorf("декодированные данные не начинаются с сигнатуры WebAssembly")
	}

	patched := js[:quote] + replacement + js[end+1:]
	if strings.Contains(patched, dataURIPrefix) {
		return "", nil, fmt.Errorf("в модуле остался ещё один data-URI — заменена не та строка")
	}
	return patched, wasm, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	outF, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer outF.Close()
	if _, err := io.Copy(outF, in); err != nil {
		return err
	}
	return outF.Close()
}

// writeChecksums writes SHA256SUMS in the same format as the bundle packer.
func writeChecksums(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var lines []string
	for _, e := range entries {
		if e.IsDir() || e.Name() == "SHA256SUMS" || e.Name() == "VERSION" || e.Name() == "LICENSE-MIT" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		lines = append(lines, fmt.Sprintf("%s *%s", hex.EncodeToString(sum[:]), e.Name()))
	}
	sort.Strings(lines)
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}
