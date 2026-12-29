[![Tests](https://github.com/nationallibraryofnorway/gowarc/actions/workflows/test.yml/badge.svg?event=push)](https://github.com/nationallibraryofnorway/gowarc/actions/workflows/test.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/nationallibraryofnorway/gowarc/v7.svg)](https://pkg.go.dev/github.com/nationallibraryofnorway/gowarc/v7)

[Releases](https://github.com/nationallibraryofnorway/gowarc/releases) · [Apache-2.0 license](LICENSE)

# gowarc

A library for creating, parsing and evaluating WARC-files, written in go.

## Moving to v7

Update imports to `github.com/nationallibraryofnorway/gowarc/v7`.
Readers and builders still return validation findings as `[]error`.
Callers that log or join findings can keep doing so. Use keyed literals for
diagnostic structs. Message wording and the number of findings may change.

Diagnostics are structured by default. Use `errors.AsType` on each finding
to inspect the canonical `HeaderFieldError.FieldName` and `Kind`, including
absent fields, or to inspect `SyntaxError.Location` and `Kind`.
`DigestError.FieldName` identifies the digest that failed verification.
`RawBlockFallbackError` reports the embedded content and failure kind when
raw fallback is enabled. `RecordFramingError.Stage` identifies framing failures.
Wrapped causes remain available through `errors.Is` and `errors.As`.

A valid extension type produces an unknown-type finding and still undergoes
core header validation. The application decides which findings it accepts.
Check all findings and handle read and close errors independently.

## Mixed chunked HTTP payload digests in v6.1

An archive can contain both correct and legacy `WARC-Payload-Digest` labels.
The correct digest covers the transfer-decoded entity. Content encodings
such as gzip remain intact. Legacy labels cover the stored chunked body,
including chunk framing. By default, only the entity digest passes validation.

With `WithLegacyChunkedDigest(true)`, use
`errors.AsType[*gowarc.LegacyChunkedDigestError](finding)` to identify a
verified legacy label. The record keeps its declared label and
`PayloadDigest()` returns the standard entity digest. Only complete,
unsegmented messages with valid framing qualify. This adds a second hash
during the existing streaming read.

Under the default warning policy, `WithFixLegacyChunkedDigest(true)`
replaces only verified legacy labels and preserves the archived HTTP bytes.
Leave `WithFixDigest` disabled to
preserve other mismatches. General digest repair replaces mismatches using
the available bytes and cannot establish historical integrity.

With `WithRepairReporting()`, applied corrections are wrapped in `*gowarc.RepairedError`. Inspect the
original issue with `errors.As` or `errors.Unwrap`. Check remaining findings
and verify output before treating repair as successful. Resource block
and payload labels are checked independently, including when their
algorithms differ.

### Ordered reconstruction and repair

Use `NewRecordBuilderFromHeader(record.WarcHeader(), WithVersion(record.Version()), opts...)`
to copy an ordered header. Copy the block from `record.Block().RawBytes()`
with `ReadFrom`, then call `Build`. The builder resolves the type even when
`WARC-Type` appears later. It appends generated fields and preserves repeated
fields. The ordinary `NewRecordBuilder` still generates an ID automatically.

Enable each desired operation independently with `WithFixLegacyChunkedDigest`,
`WithFixDigest`, `WithAddMissingDigest`, `WithFixSyntaxErrors`,
`WithFixContentLength`, `WithAddMissingRecordId` or `WithFixWarcFieldsBlockErrors`.
Use `WithRepairReporting()` to include optional digest additions in findings.
`WithRawBlockFallback()` retains unparseable embedded blocks.
`WithPreserveUnsupportedDigests()` keeps unknown labels under the warning policy.

Inspect `RepairedError.Category`, `Field`, `Original` and `Corrected`.
Changes to block bytes can require additional length and digest updates.
These findings set `Dependent` and `TriggeredBy`. Check `PreExisting` for
mismatches against the original bytes. Keep the original until verification
with repair options disabled succeeds. Close both records after use.

## Migrating to v6

Change imports to `github.com/nationallibraryofnorway/gowarc/v6`. Use `Open(path, cfg, opts...)` or
`NewReader(src, cfg, opts...)` for all layouts. Replace single-record
`Unmarshal` calls with `Next()` and reuse the reader to retain buffered bytes.
Both `Next()` and `Records()` return a `Record` with a `Position`. Check
`rec.PhysicalRange()` before persisting an offset. Plain inputs retain
physical positions in either mode.

### Reading gzip archives

[WARC 1.1 Annex D](https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1-annotated/#annex-d-informative-compression-recommendations)
recommends compressing each record independently for random access. This
layout is optional. Choose the mode according to the offsets you need.

- `ReaderConfig{}` defaults to `RecordAligned`. It reports physical file
  offsets and sizes and requires one complete record per gzip member. Non-padding
  bytes after the record cause `ErrGzipMemberTrailingData` before the
  reader returns that record, even with recovery or validation disabled.
  A record cut short by a member boundary is reported as incomplete.
- `ReaderConfig{Mode: Sequential}` reads gzip members as one decompressed
  stream starting at zero. Records can share a member or span members.
  All gzip positions have `Space == Uncompressed`, including members
  containing a single record. Exhaust the iterator
  to catch integrity errors that may arrive after the last record.

For example, to convert a gzip archive to independently compressed records,
pass the input and a temporary output to this function. Publish the output
only after success and a successful output close. This example reserializes
parsed records and can change their original wire representation.

```go
func recompress(src io.Reader, dst io.Writer) (err error) {
    reader, err := gowarc.NewReader(src, gowarc.ReaderConfig{Mode: gowarc.Sequential}, gowarc.WithStrictValidation())
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, reader.Close()) }()
    writer, err := gowarc.NewWriter(dst, gowarc.WriterConfig{Compression: gowarc.Gzip})
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, writer.Close()) }()
    for rec, readErr := range reader.Records() {
        if readErr != nil {
            return errors.Join(readErr, rec.Close())
        }
        _, writeErr := writer.Write(rec.WarcRecord)
        if err := errors.Join(writeErr, rec.Close()); err != nil {
            return err
        }
    }
    return nil
}
```

### Writing in v6

| Task | API |
| --- | --- |
| Serialize one uncompressed record | `WriteRecord(dst, record)` returns a byte count and error |
| Write to an existing stream | `NewWriter(dst, WriterConfig{})` defaults to plain WARC |
| Manage output files | `NewFileWriter(opts...)` defaults to gzip with a 1 GiB rotation target |
| Write multiple files concurrently | `NewWriterPool(count, opts...)` distributes requests round-robin |

These APIs replace `Marshaler` and `WarcFileWriter`. Constructors return errors.
The old segmentation and custom marshaler options have been removed.
All writers borrow records. Close each record yourself, including after a
failed write. A stream writer also leaves its destination open. Use
`WriterConfig.Offset` to label the starting position when appending to an
already positioned destination.

Each successful `Write` returns a `WriteResult`. Its `Position` measures the
physical bytes, including the complete gzip member when compressed.
File writers also return the final base filename, which becomes available on disk after
successful rotation or close. Check the errors from both writing and closing.
If the final filename already exists, publication fails and the new archive
stays under its temporary name. Use unique prefixes for independent writers sharing a directory.
Linux uses a no-replace rename when supported. The Linux fallback and
other Unix platforms require hard-link support.

File writers and pools support concurrent calls. Use `WriteBatch` for
related records. A batch stays on one writer and may span file rotations.
The writer checks that all blocks are available before starting a batch.
A subsequent error returns the successful prefix without rolling back bytes.
Generated warcinfo and concurrent references affect only serialized headers.

After an output failure, discard the stream writer. A file writer closes
the affected file under its temporary name (default `.open`) and starts a
fresh file on the next request. Earlier records can still refer to that
file. Use `WithFailedFileHook` to handle the retained path and error.
A failed post-publication hook leaves the final file in place. Hooks run
synchronously and must not reenter the writer or pool.

### Record framing and recovery

Full and header-only reads apply the same policy to a complete but invalid
four-byte record terminator. The expected marker is `\r\n\r\n`. Strict
validation fails, the default policy reports a warning, and
`WithNoValidation()` skips the warning. A short marker still fails the read.

Full reads retain the block until you close the record, including with
`WithNoValidation()`. Each buffer uses up to 1 MiB of memory by default
and spills additional bytes to temporary storage. Configure this with
`WithBufferMaxMemBytes` and `WithBufferTmpDir`. Use `WithHeaderOnly()`
to discard the block when you only need headers and positions. Close each
record to release its buffer and remove any temporary file.

Readers check record boundaries even with `WithNoValidation()`. CR and LF
padding is allowed before, between and after records. Check the error from
every read and exhaust `Records()` to check the entire archive. Use
`errors.Is` to match `gowarc.ErrNoRecord` for unexpected bytes and
`io.ErrUnexpectedEOF` for truncation. Use `errors.As` to inspect
`*gowarc.RecordFramingError` and its `Stage`. A short block also exposes
`*gowarc.ContentLengthError` with the declared and actual byte counts.

Choose recovery options independently. The same options apply to
`Next` and `Records`.

| Situation | Reader option | Result |
| --- | --- | --- |
| Unexpected bytes between records | `WithRecordRecovery()` | Scan for the next WARC signature or, on physical input, gzip signature. A `SkippedBytesError` reports the gap ending at the next record's offset. A failed scan returns `ErrNoRecord`. |
| Incomplete record | Default | Return an `IncompleteRecordError` and no record. |
| Inspect surviving block bytes | `WithPartialRecords()` | Return the same error and, when a usable header and length are available, a record containing the original parsed header and a raw block. |
| Complete block with malformed embedded content | `WithRawBlockFallback()` | Keep the original block bytes in a generic block with a `RawBlockFallbackError` finding. Healthy HTTP blocks retain their specialized types. |

Inspect `Record.Validation` for recovery findings even when validation is
disabled. A malformed HTTP chunk inside a complete WARC can have its own EOF
error. Check the typed finding before deciding how to handle the record.

Use `errors.As` to inspect `*gowarc.IncompleteRecordError` with or without
`WithPartialRecords()`. Its `Stage` identifies where reading stopped.
`Expected` and `Actual` count uncompressed block bytes. Both are -1 if the
header is incomplete. A missing terminator can leave both counts equal.
`Final` is true only when the reader confirmed physical EOF. A complete
gzip member containing a short WARC can have another member after it.

**Close every returned record, even on error.** With `WithPartialRecords()`,
`Records()` yields a partial record and its error together, then stops.
The available block can be read through `Block().RawBytes()`. The declared
`Content-Length`, digest labels and truncation metadata still describe the
input. Digest validation and revisit creation return the incomplete-record
error. Applications decide whether to reject, discard or rebuild the record.
Build a corrected record before writing shortened content to a new archive.

Raw fallback preserves the stored block, including malformed HTTP framing.
The WARC header and record separator are serialized normally. A retained
payload digest label is unverified. Identical-payload revisit creation is
disabled for fallback records. Explicit `WithSkipParseBlock()` bypasses
content parsing entirely.

Partial-record access and raw fallback buffer blocks using
`WithBufferMaxMemBytes` and `WithBufferTmpDir`. Both require full reads.
Header-only reads still report incomplete records without retaining bytes.

## Migrating to v4.0.0

Use Go 1.27 or later. Change gowarc imports in source, tests, and examples to
`github.com/nationallibraryofnorway/gowarc/v4`, then run:

```sh
go get github.com/nationallibraryofnorway/gowarc/v4@v4.0.0
go mod tidy
go test ./...
```

Use `RawBytes()` to copy an archived HTTP message and `PayloadBytes()` to read
or verify its entity. This applies to requests and responses.

| Reader | Bytes returned | Matching WARC header |
| --- | --- | --- |
| `RawBytes()` | Complete stored HTTP message, including headers, chunk framing and trailers | `WARC-Block-Digest` |
| `PayloadBytes()` | Entity body after removing chunk framing and trailers, with content encodings such as gzip preserved | `WARC-Payload-Digest` |

`PayloadLength()` reports the decoded byte count. `HasTrailers()` reports
actual trailer fields, including undeclared fields. Malformed chunk framing
causes a payload read error and prevents digest generation. An explicitly
truncated capture ending mid-chunk yields the recoverable entity bytes.

This follows the [community annotation to WARC 1.1](https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1-annotated/#warc-payload-digest)
and matches [Zeno’s response recorder](https://github.com/internetarchive/gowarc/blob/v0.8.103/dialer.go#L657-L704).
For archives retaining HTTP chunk framing, warcio 1.8.2 can report a mismatch
because it hashes the stored body including framing. Older gowarc records with
that digest also fail v4 payload validation. The default warning policy
preserves the stored header. To repair it, enable `WithFixDigest(true)` with
`WithSpecViolationPolicy(ErrWarn)`, then serialize the record. Repair changes
the digest used to look up identical-payload revisits.

Keep the full capture when `errors.Is(err, gowarc.ErrRevisitHasTrailers)`
holds after `ToRevisitRecord`. An empty trailer section remains eligible.
`Merge` returns a separately owned record. Close it when finished. It uses
the revisit's HTTP headers and the donor entity, regenerates framing and
recomputes the block digest and length.

Callers migrating from `github.com/nlnwa/gowarc/v3` should also update any
direct whatwg-url imports to `github.com/nationallibraryofnorway/whatwg-url`.
Options passed to `WithUrlParserOptions` must use types from the new module.
See [URI validation](#uri-validation) for parsing changes.

## What is WARC?

The WARC format offers a standard way to structure, manage and store billions of resources collected from the web and
elsewhere. It is used to build applications for harvesting, managing, accessing, mining and exchanging content.

To learn more about the WARC standard, read the specification
at https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1/

## Library documentation

### Requirements

Go 1.27 or later is required. URL validation uses whatwg-url v0.9.1.

### URI validation

`WithUrlParserOptions` now applies to URI headers and the URIs inside WARC
record IDs and identifier references. Repeated calls append options in order.
Identifiers must still have exactly one correctly positioned outer `<...>`
pair; valid non-UUID identifiers such as `<urn:example:record>` are accepted.

Default parsing accepts recoverable WHATWG issues. To reject them, pass
`url.WithFailOnValidationError()` to `WithUrlParserOptions`; failures follow
`WithSpecViolationPolicy` (ignore, warn, or fail). The updated parser's
conformance fixes can change which inputs are accepted, but validation does
not normalize stored URI text. Failed header validation also preserves the
original value, including when a warning is returned.

### Installation

```
$ go get github.com/nationallibraryofnorway/gowarc/v7
```

### Create a new WARC record

To get you started, here is a simple example of how to create a new WARC record.

```go
package main

import (
	"fmt"
	"github.com/nationallibraryofnorway/gowarc/v7"
)

func main() {
	builder := gowarc.NewRecordBuilder(gowarc.Response)
	_, err := builder.WriteString("HTTP/1.1 200 OK\nDate: Tue, 19 Sep 2016 17:18:40 GMT\nServer: Apache/2.0.54 (Ubuntu)\n" +
		"Last-Modified: Mon, 16 Jun 2013 22:28:51 GMT\nETag: \"3e45-67e-2ed02ec0\"\nAccept-Ranges: bytes\n" +
		"Content-Length: 19\nConnection: close\nContent-Type: text/plain\n\nThis is the content")
	if err != nil {
		panic(err)
	}
	builder.AddWarcHeader(gowarc.WarcRecordID, "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>")
	builder.AddWarcHeader(gowarc.WarcDate, "2006-01-02T15:04:05Z")
	builder.AddWarcHeader(gowarc.ContentLength, "257")
	builder.AddWarcHeader(gowarc.ContentType, "application/http;msgtype=response")
	builder.AddWarcHeader(gowarc.WarcBlockDigest, "sha1:B285747AD7CC57AA74BCE2E30B453C8D1CB71BA4")

	if wr, v, err := builder.Build(); err == nil {
		fmt.Println(wr, v)
	}
}
```

### godoc

For complete documentation and examples consult the godoc online at: https://pkg.go.dev/github.com/nationallibraryofnorway/gowarc/v7


## Command line tools

[warchaeology](https://github.com/nationallibraryofnorway/warchaeology) is a command line tool based on gowarc.
