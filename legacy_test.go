// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

const legacyHead = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"

func legacyRecord(tb testing.TB, raw, label string, fields WarcFields, opts ...WarcRecordOption) (WarcRecord, []error) {
	tb.Helper()
	b := NewRecordBuilder(Response, append(opts, WithRepairReporting())...)
	b.AddWarcHeader(WarcDate, "2026-01-01T00:00:00Z")
	b.AddWarcHeader(WarcTargetURI, "https://example.org/")
	b.AddWarcHeader(ContentType, "application/http; msgtype=response")
	b.AddWarcHeader(WarcPayloadDigest, label)
	for _, f := range fields {
		b.AddWarcHeader(f.Name, f.Value)
	}
	if _, err := b.WriteString(raw); err != nil {
		tb.Fatal(err)
	}
	r, v, err := b.Build()
	if err != nil {
		tb.Fatal(err)
	}
	return r, v
}

func TestLegacyChunkedDigest(t *testing.T) {
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	_, _ = z.Write([]byte("hello"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		header, body, entity string
		label                func(string) string
	}{
		{"Trailer: X-Final\r\n", "2;ext=yes\r\nhe\r\n3\r\nllo\r\n0\r\nX-Final: ok\r\n\r\n", "hello", func(s string) string {
			h := sha1.Sum([]byte(s))
			return "sha1:" + base32.StdEncoding.EncodeToString(h[:])
		}},
		{"", "0\r\n\r\n", "", func(s string) string { return fmt.Sprintf("md5:%x", md5.Sum([]byte(s))) }},
		{"Content-Encoding: gzip\r\n", fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", compressed.Len(), compressed.String()), compressed.String(), func(s string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s))) }},
		{"", "5\r\nhello\r\n0\r\n\r\n", "hello", func(s string) string {
			h := sha512.Sum512([]byte(s))
			return "sha512:" + base64.StdEncoding.EncodeToString(h[:])
		}},
	} {
		raw := legacyHead + tc.header + "\r\n" + tc.body
		for _, limit := range []int64{1, 1 << 20} {
			for _, fix := range []bool{false, true} {
				r, v := legacyRecord(t, raw, tc.label(tc.body), nil, WithBufferMaxMemBytes(limit), WithLegacyChunkedDigest(true), WithFixLegacyChunkedDigest(fix))
				defer checkClose(t, r)
				var legacy *LegacyChunkedDigestError
				var repaired *RepairedError
				var mismatch *DigestError
				if len(v) != 1 || !errors.As(v[0], &legacy) || !errors.As(v[0], &mismatch) || errors.As(v[0], &repaired) != fix {
					t.Fatalf("findings: %v", v)
				}
				want := tc.label(tc.body)
				if fix {
					want = tc.label(tc.entity)
				}
				if got := r.WarcHeader().Get(WarcPayloadDigest); got != want {
					t.Fatalf("got %s, want %s", got, want)
				}
				if got := r.Block().(PayloadBlock).PayloadDigest(); got != tc.label(tc.entity) {
					t.Fatal(got)
				}
				rd, err := r.Block().RawBytes()
				if err != nil {
					t.Fatal(err)
				}
				buf, err := io.ReadAll(rd)
				if err != nil || string(buf) != raw {
					t.Fatal("changed HTTP bytes", err)
				}
			}
		}
	}
}

func TestLegacyDigestBoundaries(t *testing.T) {
	const chunks = "2\r\nok\r\n0\r\n\r\n"
	hash := func(b string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(b))) }
	for _, tc := range []struct {
		name, body, declared, field string
		clean                       bool
	}{
		{"standard", chunks, "ok", "", true}, {"mismatch", chunks, "bad", "", false},
		{"malformed", "broken", "broken", "", false}, {"truncated", chunks, chunks, WarcTruncated, false},
		{"segment", chunks, chunks, WarcSegmentNumber, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fields WarcFields
			if tc.field == WarcTruncated {
				fields.Add(tc.field, "length")
			} else if tc.field != "" {
				fields.Add(tc.field, "1")
			}
			r, v := legacyRecord(t, legacyHead+"\r\n"+tc.body, hash(tc.declared), fields, WithFixLegacyChunkedDigest(true))
			defer checkClose(t, r)
			if r.WarcHeader().Get(WarcPayloadDigest) != hash(tc.declared) || len(v) == 0 && !tc.clean {
				t.Fatal(v)
			}
			for _, e := range v {
				if _, ok := errors.AsType[*LegacyChunkedDigestError](e); ok {
					t.Fatal(e)
				}
			}
		})
	}
}

func BenchmarkLegacyChunkedDigest(b *testing.B) {
	body := "10000\r\n" + strings.Repeat("x", 65536) + "\r\n0\r\n\r\n"
	raw := legacyHead + "\r\n" + body
	label := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprint(enabled), func(b *testing.B) {
			b.SetBytes(65536)
			b.ReportAllocs()
			for b.Loop() {
				r, _ := legacyRecord(b, raw, label, nil, WithLegacyChunkedDigest(enabled))
				if err := r.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestLegacyOptionPrecedence(t *testing.T) {
	const chunks = "2\r\nok\r\n0\r\n\r\n"
	label := func(s string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s))) }
	for _, general := range []bool{false, true} {
		var fields WarcFields
		fields.Add(WarcBlockDigest, label("wrong block"))
		raw := legacyHead + "\r\n" + chunks
		r, v := legacyRecord(t, raw, label(chunks), fields, WithFixLegacyChunkedDigest(true), WithFixDigest(general))
		defer checkClose(t, r)
		if len(v) != 2 || r.WarcHeader().Get(WarcPayloadDigest) != label("ok") {
			t.Fatal(v)
		}
		if _, fixed := errors.AsType[*RepairedError](v[0]); fixed != general {
			t.Fatal(v)
		}
		want := label("wrong block")
		if general {
			want = label(raw)
		}
		if r.WarcHeader().Get(WarcBlockDigest) != want {
			t.Fatal("unexpected block digest")
		}
	}
}

func BenchmarkLegacyRepairStorage(b *testing.B) {
	const size = 1 << 20
	chunks := fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", size, strings.Repeat("a", size))
	block := legacyHead + "\r\n" + chunks
	h := repairHeader("response", ApplicationHttp, len(block))
	h.Add(WarcPayloadDigest, repairDigest(chunks))
	h.Add(WarcRecordID, "<urn:uuid:20add669-b781-4c66-977c-000000000001>")
	var input strings.Builder
	input.WriteString("WARC/1.1\r\n")
	if _, err := h.Write(&input); err != nil {
		b.Fatal(err)
	}
	input.WriteString("\r\n" + block + "\r\n\r\n")
	for _, limit := range []int64{64 << 10, 2 << 20} {
		b.Run(fmt.Sprintf("memory=%d", limit), func(b *testing.B) {
			dir := b.TempDir()
			b.SetBytes(size)
			b.ReportAllocs()
			var measured bool
			for b.Loop() {
				reader, err := NewReader(strings.NewReader(input.String()), ReaderConfig{}, WithRawBlockFallback(), WithFixLegacyChunkedDigest(true), WithRepairReporting(), WithBufferMaxMemBytes(limit), WithBufferTmpDir(dir))
				if err != nil {
					b.Fatal(err)
				}
				for rec, err := range reader.Records() {
					if err != nil {
						b.Fatal(err)
					}
					if !measured {
						files, err := os.ReadDir(dir)
						if err != nil {
							b.Fatal(err)
						}
						var bytes int64
						for _, f := range files {
							info, err := f.Info()
							if err != nil {
								b.Fatal(err)
							}
							bytes += info.Size()
						}
						b.ReportMetric(float64(bytes), "temp-B/record")
						measured = true
					}
					if _, err := WriteRecord(io.Discard, rec.WarcRecord); err != nil {
						b.Fatal(err)
					}
					if err := rec.Close(); err != nil {
						b.Fatal(err)
					}
				}
				if err := reader.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestMixedChunkedArchive(t *testing.T) {
	const chunks = "2\r\nok\r\n0\r\n\r\n"
	const raw = legacyHead + "\r\n" + chunks
	correct, legacy, unrelated := repairDigest("ok"), repairDigest(chunks), repairDigest("other")
	labels := []string{correct, legacy, unrelated}
	var archive strings.Builder
	for _, label := range labels {
		fields := fmt.Sprintf("Content-Length: %d\r\nWARC-Payload-Digest: %s\r\n", len(raw), label)
		archive.WriteString(headerOnlyWire("response", ApplicationHttp, fields, raw) + "\r\n\r\n")
	}

	for _, fix := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair=%t", fix), func(t *testing.T) {
			reader, err := NewReader(strings.NewReader(archive.String()), ReaderConfig{},
				WithLegacyChunkedDigest(true), WithFixLegacyChunkedDigest(fix), WithRepairReporting())
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, reader)
			for _, label := range labels {
				rec, err := reader.Next()
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, rec)
				want := label
				switch label {
				case correct:
					if len(rec.Validation) != 0 {
						t.Fatal(rec.Validation)
					}
				case legacy:
					var issue *LegacyChunkedDigestError
					var action *RepairedError
					if len(rec.Validation) != 1 || !errors.As(rec.Validation[0], &issue) || errors.As(rec.Validation[0], &action) != fix {
						t.Fatal(rec.Validation)
					}
					if fix {
						want = correct
						if action.Category != RepairLegacyChunkedDigest || action.Original != legacy || action.Corrected != correct {
							t.Fatalf("unexpected repair %+v", action)
						}
						checkStrictChunkedRecord(t, rec.WarcRecord, raw)
					}
				case unrelated:
					var mismatch *DigestError
					var historical *LegacyChunkedDigestError
					var repaired *RepairedError
					if len(rec.Validation) != 1 || !errors.As(rec.Validation[0], &mismatch) || errors.As(rec.Validation[0], &historical) || errors.As(rec.Validation[0], &repaired) {
						t.Fatal(rec.Validation)
					}
				}
				if got := rec.WarcRecord.WarcHeader().Get(WarcPayloadDigest); got != want {
					t.Fatalf("got %s, want %s", got, want)
				}
			}
		})
	}
}

func checkStrictChunkedRecord(t *testing.T, rec WarcRecord, raw string) {
	t.Helper()
	var wire bytes.Buffer
	if _, err := WriteRecord(&wire, rec); err != nil {
		t.Fatal(err)
	}
	reader, err := NewReader(&wire, ReaderConfig{}, WithStrictValidation())
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, reader)
	got, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, got)
	if len(got.Validation) != 0 || readHTTP(t, got.WarcRecord.Block().RawBytes) != raw {
		t.Fatalf("strict round trip changed HTTP bytes or produced findings %v", got.Validation)
	}
}
