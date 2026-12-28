package signature

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Expected values were computed apart from this code, with another language.
func TestHMAC(t *testing.T) {
	const invoice = `{"documentNumber":"INV-0001","total":121.5}`
	for name, c := range map[string]struct {
		scheme HMAC
		body   string
		value  string
	}{
		// The example in GitHub's documentation.
		"github": {HMAC{Header: "X-Hub-Signature-256", Prefix: "sha256=", Key: []byte("It's a Secret to Everybody")},
			"Hello, World!", "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"},
		// Holded uses the whole secret as the key, "whsec_" included.
		"holded": {HMAC{Header: "x-holded-webhook-signature", Prefix: "sha256=", Key: []byte("whsec_invented-for-tests")},
			invoice, "sha256=036de8299bef3d6fc2d21b18b583576ddb87a724e661a3cf676f0a3ce1c1b4c5"},
		"base64, no prefix": {HMAC{Header: "X-Signature", Base64: true, Key: []byte("whsec_invented-for-tests")},
			invoice, "A23oKZvvPW/C0hsYtYNXbduHpyTmYaPPZ28KPOHBtMU="},
	} {
		t.Run(name, func(t *testing.T) {
			check := func(value, body string) error {
				h := http.Header{}
				if value != "" {
					h.Set(c.scheme.Header, value)
				}
				return c.scheme.Verify(h, []byte(body), time.Now())
			}
			if err := check(c.value, c.body); err != nil {
				t.Errorf("good signature refused: %v", err)
			}
			if err := check(c.value, c.body+"\n"); !errors.Is(err, ErrInvalid) {
				t.Errorf("one more byte in the body: %v", err)
			}
			if err := check("", c.body); !errors.Is(err, ErrMissing) {
				t.Errorf("no header: %v", err)
			}
			for _, bad := range []string{c.scheme.Prefix + "zz", "sha1=" + c.value, c.value[:len(c.value)-4], "x"} {
				if err := check(bad, c.body); !errors.Is(err, ErrInvalid) {
					t.Errorf("%q: %v", bad, err)
				}
			}
			h := http.Header{}
			c.scheme.Sign(h, "", []byte(c.body), time.Now())
			if got := h.Get(c.scheme.Header); got != c.value {
				t.Errorf("Sign gives %q", got)
			}
		})
	}
}

func TestStandard(t *testing.T) {
	const (
		secret = "whsec_YW4gaW52ZW50ZWQga2V5LCAzMiBieXRlcyBsb25nISE="
		body   = `{"type":"order.paid","city":"Córdoba"}`
		good   = "v1,m40MzUtF7ex5QYyNbsFmkdKgaUh2SxYn5MEvZDJxKgU="
	)
	sent := time.Unix(1800000000, 0)
	scheme, err := NewStandard(secret)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		id, stamp, signature, body string
		now                        time.Time
		want                       error
	}{
		"good":              {"evt_0001", "1800000000", good, body, sent, nil},
		"rotating keys":     {"evt_0001", "1800000000", "v1,AAAA v1a,xyz " + good, body, sent, nil},
		"at the limit":      {"evt_0001", "1800000000", good, body, sent.Add(Tolerance), nil},
		"too old":           {"evt_0001", "1800000000", good, body, sent.Add(Tolerance + time.Second), ErrTooOld},
		"from the future":   {"evt_0001", "1800000000", good, body, sent.Add(-Tolerance - time.Second), ErrTooOld},
		"other body":        {"evt_0001", "1800000000", good, body + " ", sent, ErrInvalid},
		"other id":          {"evt_0002", "1800000000", good, body, sent, ErrInvalid},
		"other time":        {"evt_0001", "1800000001", good, body, sent, ErrInvalid},
		"other version":     {"evt_0001", "1800000000", "v2," + good[3:], body, sent, ErrInvalid},
		"time not a number": {"evt_0001", "now", good, body, sent, ErrInvalid},
		"no id":             {"", "1800000000", good, body, sent, ErrMissing},
		"no signature":      {"evt_0001", "1800000000", "", body, sent, ErrMissing},
	} {
		h := http.Header{}
		h.Set("webhook-id", c.id)
		h.Set("webhook-timestamp", c.stamp)
		h.Set("webhook-signature", c.signature)
		if err := scheme.Verify(h, []byte(c.body), c.now); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	h := http.Header{}
	scheme.Sign(h, "evt_0001", []byte(body), sent)
	if got := h.Get("webhook-signature"); got != good {
		t.Errorf("Sign gives %q", got)
	}
}

// The example used by the reference libraries of Standard Webhooks.
func TestStandardReference(t *testing.T) {
	scheme, err := NewStandard("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	scheme.Sign(h, "msg_p5jXN8AQM9LWM0D4loKWxJek", []byte(`{"test": 2432232314}`), time.Unix(1614265330, 0))
	if got := h.Get("webhook-signature"); got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Errorf("got %q", got)
	}
}

func TestStandardSecrets(t *testing.T) {
	key := func(n int) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", n))) }
	for secret, ok := range map[string]bool{
		"whsec_" + key(24): true, key(64): true,
		"whsec_" + key(23): false, key(65): false, "whsec_not base64": false, "whsec_": false,
	} {
		if _, err := NewStandard(secret); (err == nil) != ok {
			t.Errorf("%q: %v", secret, err)
		}
	}
}
