package graph

import (
	"cmp"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"unicode"

	"github.com/godwit-email/godwit/backend"
)

func backfillSelect(req backend.SyncRequest) string {
	if req.PreviewFirst {
		return msgSelect + ",subject,from,replyTo,toRecipients,ccRecipients,hasAttachments,bodyPreview,internetMessageHeaders"
	}
	return msgSelect
}

type recipient struct {
	EmailAddress mail.Address `json:"emailAddress"`
}

type previewFields struct {
	Subject        string                         `json:"subject"`
	From           recipient                      `json:"from"`
	ReplyTo        []recipient                    `json:"replyTo"`
	To             []recipient                    `json:"toRecipients"`
	Cc             []recipient                    `json:"ccRecipients"`
	HasAttachments bool                           `json:"hasAttachments"`
	BodyPreview    string                         `json:"bodyPreview"`
	Headers        []struct{ Name, Value string } `json:"internetMessageHeaders"`
}

// Prefer the original headers when available: Graph can rewrite addresses to
// directory display names and has no separate References or In-Reply-To fields.
func (m graphMessage) previewContent() *backend.Content {
	h := mail.Header{}
	for _, field := range m.Headers {
		key := textproto.CanonicalMIMEHeaderKey(field.Name)
		if h[key] == nil {
			h[key] = []string{strings.TrimSpace(field.Value)}
		}
	}
	id := cmp.Or(first(headerIDs(h.Get("Message-ID"))), first(headerIDs(m.InternetMessageID)))
	from := first(addresses(h, "From", []recipient{m.From}))
	if id == "" || from == "" {
		return nil // sparse delta: fetch MIME before storing this message
	}
	date := m.ReceivedDateTime
	if date.IsZero() {
		date, _ = h.Date()
	}
	subject, err := wordDec.DecodeHeader(h.Get("Subject"))
	if err != nil || subject == "" {
		subject = m.Subject
	}
	return &backend.Content{Date: date, Preview: &backend.Preview{
		MessageID: id, Subject: strings.ToValidUTF8(subject, "�"), From: from,
		ReplyTo: first(addresses(h, "Reply-To", m.ReplyTo)),
		To:      addresses(h, "To", m.To), Cc: addresses(h, "Cc", m.Cc),
		References: headerIDs(h.Get("References")), InReplyTo: first(headerIDs(h.Get("In-Reply-To"))),
		HasAttachments: m.HasAttachments, Snippet: m.BodyPreview,
	}}
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// Keep even non-standard IDs without an @, as in the MIME parser. An
// unbracketed phrase in In-Reply-To is not a list of IDs.
func headerIDs(value string) []string {
	parts := strings.Split(strings.TrimSpace(value), "<")
	if len(parts) > 1 {
		parts = parts[1:]
	} else if strings.ContainsFunc(parts[0], unicode.IsSpace) {
		return nil
	}
	var ids []string
	for _, part := range parts {
		id, _, _ := strings.Cut(part, ">")
		id = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return -1
			}
			return r
		}, id)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func addresses(h mail.Header, key string, fallback []recipient) []string {
	list, err := h.AddressList(key)
	if err != nil || len(list) == 0 {
		list = nil
		for i := range fallback {
			list = append(list, &fallback[i].EmailAddress)
		}
	}
	var out []string
	for _, a := range list {
		addr := strings.TrimSpace(a.Address)
		if addr == "" || strings.ContainsAny(addr, "\r\n") {
			continue
		}
		if name := strings.TrimSpace(a.Name); name != "" {
			if strings.ContainsAny(name, "()<>@,;:\\\".[]\r\n") {
				name = strconv.Quote(name)
			}
			addr = name + " <" + addr + ">"
		}
		out = append(out, strings.ToValidUTF8(addr, "�"))
	}
	return out
}
