package proxy

import (
	"crypto/tls"
	"testing"
)

// The NLA leg must never negotiate TLS 1.3. Verified against a live
// Windows 11 (build 26300) RDP listener: over TLS 1.3 the server aborts
// the connection with a TLS internal_error as soon as CredSSP attaches —
// the first TSRequest never gets an answer; over TLS 1.2 the same server
// completes NTLM and answers on the merits (NTSTATUS). A cap on MaxVersion
// is the fix every third-party client ships (FreeRDP /tls:enforce:1.2,
// Boundary, every grdp fork). If someone "modernises" this config, the
// regression here is not a test failure — it is a silent "RDP doesn't
// connect on Windows 11".
func TestNLATLSCapsAtTLS12(t *testing.T) {
	cfg := nlaTLSConfig()
	if cfg.MaxVersion != tls.VersionTLS12 {
		t.Errorf("MaxVersion = %s, ждём TLS 1.2: поверх TLS 1.3 Schannel рвёт CredSSP", tls.VersionName(cfg.MaxVersion))
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %s, ждём TLS 1.2", tls.VersionName(cfg.MinVersion))
	}
	// Authenticity is the fingerprint check's job, not the chain's — RDP
	// certificates are self-signed and have no chain to verify.
	if !cfg.InsecureSkipVerify { //nolint:gosec // deliberate, see connectServer
		t.Error("InsecureSkipVerify должен быть включён — подлинность проверяет отпечаток")
	}
}
