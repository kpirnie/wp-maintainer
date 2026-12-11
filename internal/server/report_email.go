// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package server

import (
	"bytes"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
)

func (s *server) writeReportEmailDraft(body *bytes.Buffer, page completionReportPage) error {
	var plain, html bytes.Buffer
	writePlainReports(&plain, page)
	page.Download = true
	if err := s.view.ExecuteTemplate(&html, "completion-reports", page); err != nil {
		return err
	}

	subject := "Updates completed"
	if page.Audit != nil {
		subject = "Updates audit"
	} else if page.ClientID != 0 {
		subject = "Client maintenance summary"
	}
	// Fixed headers keep report content in MIME parts and leave addressing to the operator.
	parts := multipart.NewWriter(body)
	contentType := mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": parts.Boundary()})
	fmt.Fprintf(body, "Subject: %s\r\nMIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n", subject, contentType)
	for _, part := range []struct {
		mediaType string
		content   []byte
	}{{"text/plain", plain.Bytes()}, {"text/html", html.Bytes()}} {
		out, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.mediaType + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return err
		}
		encoded := quotedprintable.NewWriter(out)
		if _, err := encoded.Write(part.content); err != nil {
			return err
		}
		if err := encoded.Close(); err != nil {
			return err
		}
	}
	return parts.Close()
}
