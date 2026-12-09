/*
 * Copyright 2021 National Library of Norway.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gowarc

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestDefaultMarshaler_Marshal(t *testing.T) {
	tests := []struct {
		name         string
		recordType   RecordType
		headers      *WarcFields
		content      string
		wantSize     int64
		wantInOutput []string // strings that should appear in output
	}{
		{
			name:       "simple warcinfo record",
			recordType: Warcinfo,
			headers: &WarcFields{
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:12345678-1234-1234-1234-123456789012>"},
				&nameValue{Name: WarcDate, Value: "2024-01-15T10:30:00Z"},
				&nameValue{Name: ContentType, Value: ApplicationWarcFields},
				&nameValue{Name: ContentLength, Value: "13"},
			},
			content: "software: foo",
			wantInOutput: []string{
				"WARC/1.1",
				"WARC-Type: warcinfo",
				"WARC-Record-ID: <urn:uuid:12345678-1234-1234-1234-123456789012>",
				"WARC-Date: 2024-01-15T10:30:00Z",
				"Content-Type: application/warc-fields",
				"Content-Length: 13",
				"software: foo",
			},
		},
		{
			name:       "simple resource record",
			recordType: Resource,
			headers: &WarcFields{
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:abcdef00-1111-2222-3333-444444444444>"},
				&nameValue{Name: WarcDate, Value: "2024-02-20T14:15:00Z"},
				&nameValue{Name: WarcTargetURI, Value: "http://example.com/page.html"},
				&nameValue{Name: ContentType, Value: "text/html"},
				&nameValue{Name: ContentLength, Value: "12"},
			},
			content: "Hello World!",
			wantInOutput: []string{
				"WARC/1.1",
				"WARC-Type: resource",
				"WARC-Record-ID: <urn:uuid:abcdef00-1111-2222-3333-444444444444>",
				"WARC-Date: 2024-02-20T14:15:00Z",
				"WARC-Target-URI: http://example.com/page.html",
				"Content-Type: text/html",
				"Content-Length: 12",
				"Hello World!",
			},
		},
		{
			name:       "simple metadata record",
			recordType: Metadata,
			headers: &WarcFields{
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:99999999-aaaa-bbbb-cccc-dddddddddddd>"},
				&nameValue{Name: WarcDate, Value: "2024-03-10T08:45:30Z"},
				&nameValue{Name: WarcTargetURI, Value: "http://example.org/data"},
				&nameValue{Name: ContentType, Value: ApplicationWarcFields},
				&nameValue{Name: ContentLength, Value: "11"},
			},
			content: "author: Bob",
			wantInOutput: []string{
				"WARC/1.1",
				"WARC-Type: metadata",
				"WARC-Record-ID: <urn:uuid:99999999-aaaa-bbbb-cccc-dddddddddddd>",
				"WARC-Date: 2024-03-10T08:45:30Z",
				"WARC-Target-URI: http://example.org/data",
				"Content-Type: application/warc-fields",
				"Content-Length: 11",
				"author: Bob",
			},
		},
		{
			name:       "empty content",
			recordType: Warcinfo,
			headers: &WarcFields{
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:00000000-0000-0000-0000-000000000000>"},
				&nameValue{Name: WarcDate, Value: "2024-01-01T00:00:00Z"},
				&nameValue{Name: ContentType, Value: ApplicationWarcFields},
				&nameValue{Name: ContentLength, Value: "0"},
			},
			content: "",
			wantInOutput: []string{
				"WARC/1.1",
				"WARC-Type: warcinfo",
				"WARC-Record-ID: <urn:uuid:00000000-0000-0000-0000-000000000000>",
				"WARC-Date: 2024-01-01T00:00:00Z",
				"Content-Type: application/warc-fields",
				"Content-Length: 0",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create record
			record := createMarshalerTestRecord(tt.recordType, tt.headers, tt.content)
			defer func() {
				if err := record.Close(); err != nil {
					t.Errorf("record.Close() error = %v", err)
				}
			}()

			// Marshal record
			marshaler := NewMarshaler()
			var buf bytes.Buffer
			continuation, size, err := marshaler.Marshal(&buf, record, 0)

			// Verify no error
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// Verify no continuation (segmentation not implemented)
			if got := continuation; got != nil {
				t.Errorf("continuation = %v, want nil", got)
			}

			// Verify size is positive
			if got, bound := size, int64(0); got <= bound {
				t.Errorf("size = %v, want > %v", got, bound)
			}

			// Verify size matches actual bytes written
			if got, want := size, int64(buf.Len()); got != want {
				t.Errorf("size = %#v, want %#v", got, want)
			}

			// Get output
			output := buf.String()

			// Verify output contains expected strings
			for _, want := range tt.wantInOutput {
				if got, want := output, want; !strings.Contains(got, want) {
					t.Errorf("output = %v, want to contain %v: %s", got, want, fmt.Sprintf("output should contain: %s", want))
				}
			}

			// Verify structure: starts with WARC version
			if got := strings.HasPrefix(output, "WARC/1.1\r\n"); !got {
				t.Errorf("strings.HasPrefix(output, \"WARC/1.1\\r\\n\") = %v, want true", got)
			}

			// Verify structure: ends with double CRLF
			if got := strings.HasSuffix(output, "\r\n\r\n"); !got {
				t.Errorf("strings.HasSuffix(output, \"\\r\\n\\r\\n\") = %v, want true", got)
			}

			// Verify structure: has header separator (CRLF between headers and content)
			headerEnd := strings.Index(output, "\r\n\r\n")
			contentStart := headerEnd + 4
			contentEnd := len(output) - 4 // Remove trailing \r\n\r\n

			// Verify content matches
			actualContent := output[contentStart:contentEnd]
			if got, want := actualContent, tt.content; got != want {
				t.Errorf("actualContent = %#v, want %#v", got, want)
			}
		})
	}
}

func TestDefaultMarshaler_MarshalWithMaxSize(t *testing.T) {
	// Create a simple record
	headers := &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-record-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T00:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "5"},
	}
	record := createMarshalerTestRecord(Resource, headers, "Hello")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	// Marshal with maxSize (currently not implemented, so should ignore)
	marshaler := NewMarshaler()
	var buf bytes.Buffer
	continuation, size, err := marshaler.Marshal(&buf, record, 100)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := continuation; got != nil {
		t.Errorf("continuation = %v, want nil", got)
	} // Segmentation not implemented yet
	if got, bound := size, int64(0); got <= bound {
		t.Errorf("size = %v, want > %v", got, bound)
	}
}

func TestDefaultMarshaler_WriteRecord(t *testing.T) {
	tests := []struct {
		name         string
		recordType   RecordType
		headers      *WarcFields
		content      string
		wantContains []string
	}{
		{
			name:       "verify complete record structure",
			recordType: Warcinfo,
			headers: &WarcFields{
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
				&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
				&nameValue{Name: ContentType, Value: "text/plain"},
				&nameValue{Name: ContentLength, Value: "4"},
			},
			content: "test",
			wantContains: []string{
				"WARC/1.1\r\n",
				"WARC-Type: warcinfo\r\n",
				"WARC-Record-ID: <urn:uuid:test-id>\r\n",
				"WARC-Date: 2024-01-01T12:00:00Z\r\n",
				"Content-Type: text/plain\r\n",
				"Content-Length: 4\r\n",
				"\r\n\r\n", // separator between headers and content
				"test",
				"\r\n\r\n", // end of record
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := createMarshalerTestRecord(tt.recordType, tt.headers, tt.content)
			defer func() {
				if err := record.Close(); err != nil {
					t.Errorf("record.Close() error = %v", err)
				}
			}()

			marshaler := &defaultMarshaler{}
			var buf bytes.Buffer
			size, err := marshaler.writeRecord(&buf, record)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, bound := size, int64(0); got <= bound {
				t.Errorf("size = %v, want > %v", got, bound)
			}
			if got, want := size, int64(buf.Len()); got != want {
				t.Errorf("size = %#v, want %#v", got, want)
			}

			output := buf.String()
			for _, want := range tt.wantContains {
				if got, want := output, want; !strings.Contains(got, want) {
					t.Errorf("output = %v, want to contain %v", got, want)
				}
			}
		})
	}
}

// createMarshalerTestRecord is a helper function to create records for testing
func createMarshalerTestRecord(recordType RecordType, headers *WarcFields, content string) WarcRecord {
	rb := NewRecordBuilder(
		recordType,
		WithSpecViolationPolicy(ErrIgnore),
		WithSyntaxErrorPolicy(ErrIgnore),
		WithUnknownRecordTypePolicy(ErrIgnore),
		WithFixDigest(false),
		WithAddMissingDigest(false),
	)

	for _, nv := range *headers {
		rb.AddWarcHeader(nv.Name, nv.Value)
	}

	if _, err := rb.WriteString(content); err != nil {
		panic(err)
	}

	record, _, err := rb.Build()
	if err != nil {
		panic(err)
	}

	return record
}

// errWriter fails after writing n bytes
type errWriter struct {
	n   int
	err error
}

func (w *errWriter) Write(p []byte) (int, error) {
	if w.n <= 0 {
		return 0, w.err
	}
	if len(p) > w.n {
		w.n = 0
		return 0, w.err
	}
	w.n -= len(p)
	return len(p), nil
}

func TestDefaultMarshaler_writeRecord_ErrorAtVersion(t *testing.T) {
	record := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "4"},
	}, "test")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	m := &defaultMarshaler{}
	w := &errWriter{n: 0, err: fmt.Errorf("write version failed")}
	_, err := m.writeRecord(w, record)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "write version failed"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestDefaultMarshaler_writeRecord_ErrorAtVersionCRLF(t *testing.T) {
	record := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "4"},
	}, "test")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	m := &defaultMarshaler{}
	// Allow version string ("WARC/1.1" = 8 bytes) but fail on CRLF
	w := &errWriter{n: 8, err: fmt.Errorf("write crlf failed")}
	_, err := m.writeRecord(w, record)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "write crlf failed"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestDefaultMarshaler_writeRecord_ErrorAtHeaders(t *testing.T) {
	record := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "4"},
	}, "test")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	m := &defaultMarshaler{}
	// Allow version + CRLF (10 bytes) but fail on headers
	w := &errWriter{n: 10, err: fmt.Errorf("write headers failed")}
	_, err := m.writeRecord(w, record)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "write headers failed"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestDefaultMarshaler_writeRecord_ErrorAtContent(t *testing.T) {
	record := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "4"},
	}, "test")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	// Write the record to measure total size
	var countBuf bytes.Buffer
	m := &defaultMarshaler{}
	totalSize, err := m.writeRecord(&countBuf, record)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Create a new identical record (the first one's block has been consumed)
	record2 := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "4"},
	}, "test")
	defer func() {
		if err := record2.Close(); err != nil {
			t.Errorf("record2.Close() error = %v", err)
		}
	}()

	// Allow all bytes except content(4) + end marker(4) = 8 bytes
	w := &errWriter{n: int(totalSize) - 8, err: fmt.Errorf("write content failed")}
	_, err = m.writeRecord(w, record2)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "write content failed"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestDefaultMarshaler_writeRecord_ErrorAtEndMarker(t *testing.T) {
	record := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "0"},
	}, "")
	defer func() {
		if err := record.Close(); err != nil {
			t.Errorf("record.Close() error = %v", err)
		}
	}()

	// Write the record successfully to determine total size minus the end marker
	var countBuf bytes.Buffer
	m := &defaultMarshaler{}
	totalSize, err := m.writeRecord(&countBuf, record)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Now create an identical record and fail at the end marker
	record2 := createMarshalerTestRecord(Warcinfo, &WarcFields{
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:test-id>"},
		&nameValue{Name: WarcDate, Value: "2024-01-01T12:00:00Z"},
		&nameValue{Name: ContentType, Value: "text/plain"},
		&nameValue{Name: ContentLength, Value: "0"},
	}, "")
	defer func() {
		if err := record2.Close(); err != nil {
			t.Errorf("record2.Close() error = %v", err)
		}
	}()

	// Allow all bytes except the last 4 (end marker \r\n\r\n)
	w := &errWriter{n: int(totalSize) - 4, err: fmt.Errorf("write end marker failed")}
	_, err = m.writeRecord(w, record2)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "write end marker failed"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func Test_writeRecord_RawBytesError(t *testing.T) {
	// Exercise the writeRecord error path where Block().RawBytes() fails.
	// Use the Unmarshaler with a non-seekable reader to get an uncached HTTP response block,
	// then consume it to make RawBytes() fail on re-access.
	rawWARC := "WARC/1.1\r\n" +
		"WARC-Type: response\r\n" +
		"WARC-Target-URI: http://example.com\r\n" +
		"WARC-Date: 2016-09-19T18:03:53Z\r\n" +
		"WARC-Record-ID: <urn:uuid:fff0cecc-0221-11e7-adb1-0242ac120008>\r\n" +
		"Content-Type: application/http;msgtype=response\r\n" +
		"Content-Length: 42\r\n" +
		"\r\n" +
		"HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ntest" +
		"\r\n\r\n"

	u := NewUnmarshaler(WithSpecViolationPolicy(ErrIgnore), WithSyntaxErrorPolicy(ErrIgnore))
	rec, _, _, err := u.Unmarshal(bufio.NewReader(io.NopCloser(strings.NewReader(rawWARC))))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() {
		if err := rec.Close(); err != nil {
			t.Errorf("rec.Close() error = %v", err)
		}
	}()

	// Consume the block to make it inaccessible
	r, err := rec.Block().RawBytes()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, _ = io.ReadAll(r)

	// Now marshal should fail because RawBytes() returns errContentReAccessed
	m := &defaultMarshaler{}
	var buf bytes.Buffer
	_, err = m.writeRecord(&buf, rec)
	if err == nil {
		t.Errorf("err: expected an error")
	}
}

// prefixWriter accepts up to limit bytes, then returns the specified error.
type prefixWriter struct {
	bytes []byte
	limit int
	err   error
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	n := min(len(p), w.limit-len(w.bytes))
	w.bytes = append(w.bytes, p[:n]...)
	if n < len(p) {
		return n, w.err
	}
	return n, nil
}

func TestMarshalHTTPPartialWrites(t *testing.T) {
	const head = "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n"
	const raw = head + "hello"
	rec := captureHTTP(t, Response, raw)
	m := NewMarshaler()
	var full bytes.Buffer
	if _, _, err := m.Marshal(&full, rec, 0); err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(full.Bytes(), []byte(raw))
	if start < 0 || full.String()[start:] != raw+"\r\n\r\n" {
		t.Fatal("incorrect serialized block")
	}
	for _, limit := range []int{start + 2, start + len(head) + 2} {
		for _, writeErr := range []error{nil, io.ErrClosedPipe} {
			w := &prefixWriter{limit: limit, err: writeErr}
			_, n, err := m.Marshal(w, rec, 0)
			want := writeErr
			if want == nil {
				want = io.ErrShortWrite
			}
			if err != want || n != int64(limit) || !bytes.Equal(w.bytes, full.Bytes()[:limit]) {
				t.Errorf("limit %d: wrote %d bytes, error %v, want %v", limit, n, err, want)
			}
		}
	}
}

// wrappedBlock exercises the public RawBytes fallback with a custom block type.
type wrappedBlock struct{ Block }

func TestWriteBlockContentHTTP(t *testing.T) {
	for _, head := range []string{"GET / HTTP/1.1\r\nHost: example.org\r\n\r\n", "HTTP/1.1 200 OK\r\n\r\n"} {
		for _, body := range []string{"", "content"} {
			for _, custom := range []bool{false, true} {
				raw := head + body
				bd, _ := newDigest("sha1", Base32)
				pd, _ := newDigest("sha1", Base32)
				block, _, err := newHttpBlock(newOptions(), &WarcFields{}, strings.NewReader(raw), bd, pd)
				if err != nil {
					t.Fatal(err)
				}
				var src Block = block
				if custom {
					src = wrappedBlock{block}
				}
				var out bytes.Buffer
				n, err := writeBlockContent(&out, src)
				if err != nil || n != int64(len(raw)) || out.String() != raw {
					t.Fatalf("serialized %q, count %d, error %v", out.String(), n, err)
				}
				n, err = writeBlockContent(&out, src)
				if err != errContentReAccessed || n != 0 || out.String() != raw {
					t.Fatalf("one-shot body reopened: count %d, error %v", n, err)
				}
				checkClose(t, block)
			}
		}
	}
}
