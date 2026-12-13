package alexa

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"
)

const (
	testSkill = "amzn1.ask.skill.00000000-0000-0000-0000-000000000000"
	testURL   = "https://s3.amazonaws.com/echo.api/echo-api-cert.pem"
)

var testNow = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

// testPKI is a private CA plus a signing certificate, standing in for Amazon's.
type testPKI struct {
	roots *x509.CertPool
	key   *rsa.PrivateKey
	pem   []byte // leaf + CA
}

func newPKI(t *testing.T, san string, notAfter time.Time) testPKI {
	t.Helper()
	caKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"},
		NotBefore: testNow.Add(-time.Hour), NotAfter: testNow.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: san},
		DNSNames:  []string{san},
		NotBefore: testNow.Add(-time.Hour), NotAfter: notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	return testPKI{roots: roots, key: key, pem: out}
}

func (p testPKI) sign(body []byte) string {
	sum := sha256.Sum256(body)
	sig, _ := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	return base64.StdEncoding.EncodeToString(sig)
}

func (p testPKI) verifier() *Verifier {
	return &Verifier{
		SkillID: testSkill, Roots: p.roots, Now: func() time.Time { return testNow },
		Fetch: func(context.Context, string) ([]byte, error) { return p.pem, nil },
	}
}

func body(ts time.Time, skill string) []byte {
	return []byte(fmt.Sprintf(`{"version":"1.0",
	 "session":{"new":true,"sessionId":"s1","application":{"applicationId":%q}},
	 "context":{"System":{"application":{"applicationId":%q}}},
	 "request":{"type":"IntentRequest","requestId":"r1","timestamp":%q,
	            "intent":{"name":"GetServerStatusIntent"}}}`, skill, skill, ts.Format(time.RFC3339)))
}

func headers(certURL, sig string) http.Header {
	h := http.Header{}
	h.Set("SignatureCertChainUrl", certURL)
	h.Set("Signature-256", sig)
	return h
}

func TestVerifyAcceptsValidRequest(t *testing.T) {
	pki := newPKI(t, certSAN, testNow.Add(24*time.Hour))
	b := body(testNow.Add(-10*time.Second), testSkill)
	req, err := pki.verifier().Verify(context.Background(), headers(testURL, pki.sign(b)), b)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if req.Request.Intent.Name != IntentServerStatus {
		t.Errorf("intent = %q", req.Request.Intent.Name)
	}
}

func TestValidateCertURL(t *testing.T) {
	tests := []struct {
		url string
		ok  bool
	}{
		{"https://s3.amazonaws.com/echo.api/echo-api-cert.pem", true},
		{"https://s3.amazonaws.com:443/echo.api/echo-api-cert.pem", true},
		{"https://S3.AMAZONAWS.COM/echo.api/echo-api-cert.pem", true},
		{"HTTPS://s3.amazonaws.com/echo.api/../echo.api/echo-api-cert.pem", true},
		{"", false},
		{"http://s3.amazonaws.com/echo.api/echo-api-cert.pem", false},
		{"https://notamazon.com/echo.api/echo-api-cert.pem", false},
		{"https://s3.amazonaws.com.evil.com/echo.api/echo-api-cert.pem", false},
		{"https://s3.amazonaws.com/EcHo.aPi/echo-api-cert.pem", false},
		{"https://s3.amazonaws.com/invalid.path/echo-api-cert.pem", false},
		{"https://s3.amazonaws.com/echo.api/../invalid.path/echo-api-cert.pem", false},
		{"https://s3.amazonaws.com:563/echo.api/echo-api-cert.pem", false},
		{"https://user@s3.amazonaws.com/echo.api/echo-api-cert.pem", false},
	}
	for _, tt := range tests {
		err := ValidateCertURL(tt.url)
		if (err == nil) != tt.ok {
			t.Errorf("ValidateCertURL(%q) = %v, want ok=%v", tt.url, err, tt.ok)
		}
	}
}

func TestVerifyRejects(t *testing.T) {
	pki := newPKI(t, certSAN, testNow.Add(24*time.Hour))
	good := body(testNow, testSkill)

	tests := []struct {
		name    string
		pki     testPKI
		certURL string
		body    []byte
		sig     func(b []byte) string
	}{
		{"bad cert URL", pki, "https://evil.com/echo.api/cert.pem", good, pki.sign},
		{"http cert URL", pki, "http://s3.amazonaws.com/echo.api/cert.pem", good, pki.sign},
		{"missing signature", pki, testURL, good, func([]byte) string { return "" }},
		{"signature not base64", pki, testURL, good, func([]byte) string { return "%%%" }},
		{"signature for other body", pki, testURL, good, func([]byte) string { return pki.sign([]byte("other")) }},
		{"old timestamp", pki, testURL, body(testNow.Add(-151*time.Second), testSkill), pki.sign},
		{"future timestamp", pki, testURL, body(testNow.Add(151*time.Second), testSkill), pki.sign},
		{"wrong skill ID", pki, testURL, body(testNow, "amzn1.ask.skill.other"), pki.sign},
	}
	wrongSAN := newPKI(t, "evil.example.com", testNow.Add(24*time.Hour))
	expired := newPKI(t, certSAN, testNow.Add(-time.Minute))
	untrusted := newPKI(t, certSAN, testNow.Add(24*time.Hour))
	tests = append(tests,
		struct {
			name    string
			pki     testPKI
			certURL string
			body    []byte
			sig     func(b []byte) string
		}{"SAN without echo-api.amazon.com", wrongSAN, testURL, good, wrongSAN.sign},
		struct {
			name    string
			pki     testPKI
			certURL string
			body    []byte
			sig     func(b []byte) string
		}{"expired certificate", expired, testURL, good, expired.sign},
	)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.pki.verifier().Verify(context.Background(), headers(tt.certURL, tt.sig(tt.body)), tt.body)
			if !errors.Is(err, ErrVerify) {
				t.Fatalf("err = %v, want ErrVerify", err)
			}
		})
	}

	t.Run("chain not trusted", func(t *testing.T) {
		v := untrusted.verifier()
		v.Roots = pki.roots // a different CA
		_, err := v.Verify(context.Background(), headers(testURL, untrusted.sign(good)), good)
		if !errors.Is(err, ErrVerify) {
			t.Fatalf("err = %v, want ErrVerify", err)
		}
	})
}

func TestSkipSignatureStillChecksSkillID(t *testing.T) {
	v := &Verifier{SkillID: testSkill, SkipSignature: true}
	old := body(testNow.Add(-time.Hour), testSkill) // timestamp isn't checked in skip mode
	if _, err := v.Verify(context.Background(), http.Header{}, old); err != nil {
		t.Fatalf("skip mode rejected a valid request: %v", err)
	}
	if _, err := v.Verify(context.Background(), http.Header{}, body(testNow, "amzn1.ask.skill.other")); !errors.Is(err, ErrVerify) {
		t.Fatalf("skip mode accepted the wrong skill ID: %v", err)
	}
}

func TestCertIsDownloadedOnce(t *testing.T) {
	pki := newPKI(t, certSAN, testNow.Add(24*time.Hour))
	v := pki.verifier()
	n := 0
	v.Fetch = func(context.Context, string) ([]byte, error) { n++; return pki.pem, nil }
	for i := 0; i < 3; i++ {
		b := body(testNow, testSkill)
		if _, err := v.Verify(context.Background(), headers(testURL, pki.sign(b)), b); err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
}
