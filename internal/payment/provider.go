// Package payment moves money for bookings: deposits through a payment
// provider, cash at the counter, and refunds.
//
// Real providers (Omise, Stripe) plug in behind the Provider interface. The
// built-in Demo provider needs no account: it pretends to make a PromptPay
// QR code and lets the customer press "simulate payment", which sends a
// signed webhook through exactly the same code a real provider's would.
package payment

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Charge is what a provider returns when asked to collect money.
type Charge struct {
	Ref string `json:"ref"` // the provider's id for this charge
	// Instructions tell the customer how to pay, e.g. a PromptPay QR payload.
	Instructions string `json:"instructions"`
}

// Event is a webhook from the provider, already checked to be genuine.
type Event struct {
	ID        string // the provider's event id; the same event may arrive twice
	ChargeRef string
	Succeeded bool // false means the charge failed
}

// Provider is a payment company. Every call carries an idempotency key, so
// retrying after a timeout never charges or refunds twice.
type Provider interface {
	Name() string
	CreateCharge(ctx context.Context, amount int64, description, idempotencyKey string) (Charge, error)
	Refund(ctx context.Context, chargeRef string, amount int64, idempotencyKey string) (refundRef string, err error)
	// ParseWebhook reads a webhook and refuses it unless it is signed by
	// the provider.
	ParseWebhook(h http.Header, body []byte) (Event, error)
}

var ErrBadSignature = errors.New("webhook signature does not match")

// Demo is a pretend provider for development and demos. Its webhooks are
// signed with HMAC-SHA256 using Secret, the same scheme Stripe and Omise use
// in spirit, so the signature check is real.
type Demo struct {
	Secret []byte
}

func (Demo) Name() string { return "demo" }

func (Demo) CreateCharge(_ context.Context, amount int64, description, key string) (Charge, error) {
	// The same key gives the same charge, as a real provider would.
	sum := sha256.Sum256([]byte("charge:" + key))
	ref := "demo_ch_" + hex.EncodeToString(sum[:8])
	return Charge{
		Ref:          ref,
		Instructions: fmt.Sprintf("DEMO PROMPTPAY %s %d.%02d THB", ref, amount/100, amount%100),
	}, nil
}

func (Demo) Refund(_ context.Context, chargeRef string, _ int64, key string) (string, error) {
	sum := sha256.Sum256([]byte("refund:" + key))
	return "demo_re_" + hex.EncodeToString(sum[:8]), nil
}

type demoEvent struct {
	ID        string `json:"id"`
	ChargeRef string `json:"chargeRef"`
	Succeeded bool   `json:"succeeded"`
	Time      int64  `json:"time"`
}

// sign returns the signature header value for body.
func (d Demo) sign(body []byte) string {
	mac := hmac.New(sha256.New, d.Secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SimulatePayment builds the webhook the provider would send when the
// customer pays, signed and ready to post to /api/webhooks/demo.
func (d Demo) SimulatePayment(chargeRef string) (body []byte, signature string) {
	id := make([]byte, 8)
	rand.Read(id)
	body, _ = json.Marshal(demoEvent{
		ID: "demo_ev_" + hex.EncodeToString(id), ChargeRef: chargeRef, Succeeded: true, Time: time.Now().Unix(),
	})
	return body, d.sign(body)
}

// SignatureHeader carries the demo webhook's HMAC.
const SignatureHeader = "Demo-Signature"

func (d Demo) ParseWebhook(h http.Header, body []byte) (Event, error) {
	got, err := hex.DecodeString(h.Get(SignatureHeader))
	if err != nil || !hmac.Equal(got, mustHex(d.sign(body))) {
		return Event{}, ErrBadSignature
	}
	var ev demoEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return Event{}, err
	}
	// Refuse old events, so a captured webhook cannot be replayed later.
	if age := time.Since(time.Unix(ev.Time, 0)); age > 10*time.Minute || age < -time.Minute {
		return Event{}, errors.New("webhook is too old")
	}
	return Event{ID: ev.ID, ChargeRef: ev.ChargeRef, Succeeded: ev.Succeeded}, nil
}

func mustHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

// NewKey returns a random UUID (version 4) for an idempotency key.
func NewKey() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
