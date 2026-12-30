// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"errors"
	"strings"
	"testing"
)

func TestHeaderDiagnostics(t *testing.T) {
	for _, v := range []*WarcVersion{V1_0, V1_1} {
		for _, tc := range []struct {
			field  string
			kind   HeaderViolationKind
			mutate func(*WarcFields)
		}{
			{WarcTargetURI, MissingRequiredField, func(h *WarcFields) { h.Delete(WarcTargetURI) }},
			{WarcType, MissingRequiredField, func(h *WarcFields) { h.Delete(WarcType) }},
			{WarcType, InvalidFieldValue, func(h *WarcFields) { h.Set(WarcType, "") }},
			{WarcType, InvalidFieldValue, func(h *WarcFields) { h.Set(WarcType, "invalid type") }},
			{WarcType, UnknownRecordType, func(h *WarcFields) { h.Set(WarcType, "X-original") }},
			{WarcPayloadDigest, InvalidFieldValue, func(h *WarcFields) { h.Set(WarcPayloadDigest, "sha1:ABC") }},
			{WarcBlockDigest, InvalidFieldValue, func(h *WarcFields) { h.Set(WarcBlockDigest, "foreign:ABC") }},
			{WarcDate, InvalidFieldValue, func(h *WarcFields) { h.Set(WarcDate, "bad") }},
			{WarcTargetURI, DuplicateField, func(h *WarcFields) { h.Add(WarcTargetURI, "https://other.org/") }},
			{WarcProfile, ProhibitedField, func(h *WarcFields) { h.Add(WarcProfile, "https://other.org/") }},
		} {
			h := specTestHeader(Resource)
			tc.mutate(h)
			_, issues, err := validateHeader(h, v, newOptions())
			if err != nil || len(issues) != 1 {
				t.Fatalf("%v %s: %v %v", v, tc.field, issues, err)
			}
			e, ok := errors.AsType[*HeaderFieldError](issues[0])
			if !ok || e.FieldName != tc.field || e.Kind != tc.kind {
				t.Fatalf("%s: %#v", tc.field, issues)
			}
			_, _, err = validateHeader(h, v, newOptions(WithStrictValidation()))
			if strict, ok := errors.AsType[*HeaderFieldError](err); !ok || strict.Kind != e.Kind || strict.FieldName != e.FieldName {
				t.Fatalf("strict: %v", err)
			}
		}
	}
}

func TestExtensionCoreValidation(t *testing.T) {
	h := specTestHeader(Resource)
	h.Set(WarcType, "Custom")
	h.Set(WarcDate, "bad")
	h.Set(WarcRecordID, "bad")
	_, issues, err := validateHeader(h, V1_1, newOptions())
	if err != nil || len(issues) != 3 || h.Get(WarcType) != "Custom" {
		t.Fatalf("%v %v", issues, err)
	}
}

func TestStructuredFallback(t *testing.T) {
	for _, tc := range []struct {
		media, body string
		content     EmbeddedContentKind
		kind        BlockFailureKind
	}{
		{"application/http", "GET /bad%zz HTTP/1.1\r\n\r\n", EmbeddedRequest, BlockParseFailure},
		{"application/http", "HTTP/1.1 broken\r\n\r\n", EmbeddedResponse, BlockParseFailure},
		{"application/http", "bad", EmbeddedHTTP, ShortHTTPHeader},
		{"application/warc-fields", "Title: =?Windows-1252?Q?Caf=E9?=\r\n", EmbeddedWARCFields, BlockFieldDecoding},
	} {
		b := NewRecordBuilder(Resource, WithRawBlockFallback())
		b.AddWarcHeader(ContentType, tc.media)
		if _, err := b.Write([]byte(tc.body)); err != nil {
			t.Fatal(err)
		}
		r, issues, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		checkClose(t, r)
		e, ok := errors.AsType[*RawBlockFallbackError](errors.Join(issues...))
		if !ok || e.Kind != tc.kind || e.Content != tc.content {
			t.Fatalf("%#v %v", e, issues)
		}
	}
}

func TestDiagnosticReader(t *testing.T) {
	for _, opt := range []WarcRecordOption{WithHeaderOnly(), WithRawBlockFallback()} {
		r, err := NewReader(strings.NewReader(strings.Replace(framingRecord(), "WARC-Target-URI:", "X-Old:", 1)), ReaderConfig{}, opt)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		e, ok := errors.AsType[*HeaderFieldError](errors.Join(rec.Validation...))
		if !ok || e.Kind != MissingRequiredField || e.FieldName != WarcTargetURI {
			t.Fatal(rec.Validation)
		}
		checkClose(t, &rec)
		checkClose(t, r)
	}
}

func TestDiagnosticLocations(t *testing.T) {
	for _, tc := range []struct {
		old      string
		location SyntaxLocation
	}{
		{"WARC/1.1\r\n", VersionLine},
		{"Content-Length: 5\r\n", OuterHeader},
	} {
		wire := strings.Replace(framingRecord(), tc.old, strings.Replace(tc.old, "\r", "", 1), 1)
		r, err := NewReader(strings.NewReader(wire), ReaderConfig{}, WithStrictValidation())
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Next()
		checkClose(t, r)
		if syntax, ok := errors.AsType[*SyntaxError](err); !ok || syntax.Location != tc.location || syntax.Kind != MissingCR {
			t.Errorf("%s: %v", tc.location, err)
		}
	}
}

func TestFieldsMarkerDiagnostics(t *testing.T) {
	for _, marker := range []string{"\r", "\rextra\r\n"} {
		body := "Foo: bar\r\n" + marker
		h := repairHeader("resource", ApplicationWarcFields, len(body))
		h.Add(WarcRecordID, "<urn:uuid:20add669-b781-4c66-977c-000000000001>")
		r, issues := rebuildForTest(t, h, body, WithBlockErrorPolicy(ErrWarn))
		checkClose(t, r)
		e, ok := errors.AsType[*SyntaxError](errors.Join(issues...))
		if !ok || e.Kind != MissingFieldsTerminator || e.Location != EmbeddedFields || e.Line != 2 {
			t.Errorf("embedded marker %q: %#v (%v)", marker, e, issues)
		}
	}

	wire := strings.Replace(framingRecord(), "\r\n\r\nblock", "\r\n\rextra\r\nblock", 1)
	reader, err := NewReader(strings.NewReader(wire), ReaderConfig{}, WithStrictValidation())
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, reader)
	_, err = reader.Next()
	e, ok := errors.AsType[*SyntaxError](err)
	if !ok || e.Kind != MissingFieldsTerminator || e.Location != OuterHeader || e.Line != 8 {
		t.Errorf("outer marker: %#v (%v)", e, err)
	}
}
