package alexa

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

// Amazon's requirements for self-hosted skills:
// https://developer.amazon.com/en-US/docs/alexa/custom-skills/host-a-custom-skill-as-a-web-service.html
const (
	certHost       = "s3.amazonaws.com"
	certPathPrefix = "/echo.api/"
	certSAN        = "echo-api.amazon.com"
	MaxRequestAge  = 150 * time.Second
	maxCertBytes   = 64 << 10
	maxCachedCerts = 16
)

// ErrVerify is wrapped by every verification failure, so callers can answer 400.
var ErrVerify = errors.New("alexa: verification failed")

func fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrVerify, fmt.Sprintf(format, args...))
}

// Verifier checks that a request really comes from Alexa and is meant for this skill.
type Verifier struct {
	SkillID string
	// SkipSignature skips the certificate, signature and timestamp checks. For local curl
	// testing only (ALEXA_SKIP_VERIFY); the skill ID is still checked.
	SkipSignature bool

	Roots  *x509.CertPool                                            // nil = system roots
	Fetch  func(ctx context.Context, certURL string) ([]byte, error) // nil = HTTPS GET
	Now    func() time.Time                                          // nil = time.Now
	Client *http.Client                                              // used by the default Fetch

	mu    sync.Mutex
	cache map[string][]*x509.Certificate // cert URL → parsed chain (leaf first)
}

// Verify checks the headers and raw body and returns the decoded request.
func (v *Verifier) Verify(ctx context.Context, h http.Header, body []byte) (*RequestEnvelope, error) {
	if v.SkillID == "" {
		return nil, fail("no skill ID configured")
	}
	if !v.SkipSignature {
		if err := v.verifySignature(ctx, h.Get("SignatureCertChainUrl"), h.Get("Signature-256"), body); err != nil {
			return nil, err
		}
	}

	var req RequestEnvelope
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fail("invalid JSON: %v", err)
	}
	if !v.SkipSignature {
		if err := checkTimestamp(req.Request.Timestamp, v.now()); err != nil {
			return nil, err
		}
	}
	if err := checkSkillID(&req, v.SkillID); err != nil {
		return nil, err
	}
	return &req, nil
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// ValidateCertURL checks the SignatureCertChainUrl header: https, host s3.amazonaws.com
// (case-insensitive), port 443 if given, and a normalized path starting with /echo.api/
// (case-sensitive).
func ValidateCertURL(raw string) error {
	if raw == "" {
		return fail("missing SignatureCertChainUrl")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fail("invalid SignatureCertChainUrl")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fail("SignatureCertChainUrl must use https")
	}
	if !strings.EqualFold(u.Hostname(), certHost) {
		return fail("SignatureCertChainUrl host must be %s", certHost)
	}
	if p := u.Port(); p != "" && p != "443" {
		return fail("SignatureCertChainUrl port must be 443")
	}
	if u.User != nil {
		return fail("SignatureCertChainUrl must not contain credentials")
	}
	if !strings.HasPrefix(path.Clean("/"+u.Path), certPathPrefix) {
		return fail("SignatureCertChainUrl path must start with %s", certPathPrefix)
	}
	return nil
}

func (v *Verifier) verifySignature(ctx context.Context, certURL, sig string, body []byte) error {
	if err := ValidateCertURL(certURL); err != nil {
		return err
	}
	if sig == "" {
		return fail("missing Signature-256")
	}
	rawSig, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return fail("Signature-256 is not base64")
	}
	chain, err := v.chain(ctx, certURL)
	if err != nil {
		return err
	}
	leaf := chain[0]

	// Validity dates, SAN and the chain up to a trusted root, checked on every request
	// (the cache only saves the download).
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName:       certSAN,
		Intermediates: inter,
		Roots:         v.Roots,
		CurrentTime:   v.now(),
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		return fail("signing certificate: %v", err)
	}

	pub, ok := leaf.PublicKey.(*rsa.PublicKey)
	if !ok {
		return fail("signing certificate has no RSA key")
	}
	sum := sha256.Sum256(body)
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], rawSig); err != nil {
		return fail("signature does not match the request body")
	}
	return nil
}

// chain returns the parsed certificate chain for certURL, downloading it once.
func (v *Verifier) chain(ctx context.Context, certURL string) ([]*x509.Certificate, error) {
	v.mu.Lock()
	if c, ok := v.cache[certURL]; ok {
		v.mu.Unlock()
		return c, nil
	}
	v.mu.Unlock()

	fetch := v.Fetch
	if fetch == nil {
		fetch = v.download
	}
	data, err := fetch(ctx, certURL)
	if err != nil {
		return nil, fail("download certificate: %v", err)
	}
	var chain []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fail("parse certificate: %v", err)
		}
		chain = append(chain, c)
	}
	if len(chain) == 0 {
		return nil, fail("no certificate at SignatureCertChainUrl")
	}

	v.mu.Lock()
	if v.cache == nil || len(v.cache) >= maxCachedCerts {
		v.cache = map[string][]*x509.Certificate{}
	}
	v.cache[certURL] = chain
	v.mu.Unlock()
	return chain, nil
}

func (v *Verifier) download(ctx context.Context, certURL string) ([]byte, error) {
	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, certURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCertBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCertBytes {
		return nil, errors.New("certificate chain too large")
	}
	return data, nil
}

func checkTimestamp(ts string, now time.Time) error {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return fail("invalid request timestamp")
	}
	if d := now.Sub(t); d > MaxRequestAge || d < -MaxRequestAge {
		return fail("request timestamp is more than %s off", MaxRequestAge)
	}
	return nil
}

// checkSkillID requires every application ID present to match, and at least one present.
func checkSkillID(req *RequestEnvelope, want string) error {
	var ids []string
	if req.Session != nil {
		ids = append(ids, req.Session.Application.ApplicationID)
	}
	if req.Context != nil {
		ids = append(ids, req.Context.System.Application.ApplicationID)
	}
	if len(ids) == 0 {
		return fail("request has no application ID")
	}
	for _, id := range ids {
		if id != want {
			return fail("request is for another skill")
		}
	}
	return nil
}
