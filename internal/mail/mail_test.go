package mail

import (
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
)

// The built message must parse back to the same Thai subject and body.
func TestBuildRoundTrip(t *testing.T) {
	raw, err := build("The Initiative Portal <no-reply@portal.test>", "ploy@example.com",
		"รหัสยืนยันอีเมล 042917", "สวัสดีคุณพลอย\n\nรหัสของคุณคือ 042917")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}

	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != "รหัสยืนยันอีเมล 042917" {
		t.Errorf("subject: %q %v", subject, err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(body), "\r\n", "\n"); got != "สวัสดีคุณพลอย\n\nรหัสของคุณคือ 042917" {
		t.Errorf("body: %q", got)
	}
	if got := address("The Initiative Portal <no-reply@portal.test>"); got != "no-reply@portal.test" {
		t.Errorf("address: %q", got)
	}
}

func TestBuildRefusesHeaderInjection(t *testing.T) {
	if _, err := build("a@b.c", "x@y.z\r\nBcc: everyone@example.com", "hi", "body"); err == nil {
		t.Error("a line break in To must be refused")
	}
}
