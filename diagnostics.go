// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

// HeaderViolationKind describes the rule violated independently of severity.
type HeaderViolationKind string

const (
	MissingRequiredField    HeaderViolationKind = "missing-required"
	MissingRecommendedField HeaderViolationKind = "missing-recommended"
	InvalidFieldValue       HeaderViolationKind = "invalid-value"
	DuplicateField          HeaderViolationKind = "duplicate"
	ProhibitedField         HeaderViolationKind = "prohibited"
	UnknownRecordType       HeaderViolationKind = "unknown-record-type"
	InconsistentFields      HeaderViolationKind = "inconsistent"
)

// SyntaxViolationKind identifies a syntax diagnostic without parsing its text.
type SyntaxViolationKind string
type SyntaxLocation string

const (
	MissingCR               SyntaxViolationKind = "missing-cr"
	MissingNewline          SyntaxViolationKind = "missing-newline"
	MissingFieldSeparator   SyntaxViolationKind = "missing-field-separator"
	InvalidFieldName        SyntaxViolationKind = "invalid-field-name"
	InvalidSyntaxValue      SyntaxViolationKind = "invalid-field-value"
	FieldDecoding           SyntaxViolationKind = "field-decoding"
	InvalidContinuation     SyntaxViolationKind = "invalid-continuation"
	MissingVersion          SyntaxViolationKind = "missing-version"
	UnsupportedVersion      SyntaxViolationKind = "unsupported-version"
	MissingFieldsTerminator SyntaxViolationKind = "missing-fields-terminator"
	MissingHTTPTerminator   SyntaxViolationKind = "missing-http-terminator"
	IncompleteLine          SyntaxViolationKind = "incomplete-line"

	VersionLine    SyntaxLocation = "version"
	OuterHeader    SyntaxLocation = "warc-header"
	EmbeddedFields SyntaxLocation = "warc-fields"
	HTTPHeader     SyntaxLocation = "http-header"
)

type EmbeddedContentKind string
type BlockFailureKind string

const (
	EmbeddedRequest    EmbeddedContentKind = "http-request"
	EmbeddedResponse   EmbeddedContentKind = "http-response"
	EmbeddedHTTP       EmbeddedContentKind = "http"
	EmbeddedWARCFields EmbeddedContentKind = "warc-fields"

	BlockParseFailure  BlockFailureKind = "parse"
	ShortHTTPHeader    BlockFailureKind = "short-header"
	MissingTerminator  BlockFailureKind = "missing-terminator"
	BlockFieldDecoding BlockFailureKind = "field-decoding"
	PayloadUnavailable BlockFailureKind = "payload-unavailable"
)

func headerIssue(field string, kind HeaderViolationKind, msg string) *HeaderFieldError {
	return &HeaderFieldError{FieldName: field, Kind: kind, Msg: msg}
}

func invalidHeader(field string, err error) *HeaderFieldError {
	if e, ok := err.(*HeaderFieldError); ok {
		return e
	}
	return &HeaderFieldError{FieldName: field, Kind: InvalidFieldValue, Msg: err.Error(), Err: err}
}

func duplicateField(field string) *HeaderFieldError {
	return headerIssue(field, DuplicateField, "field occurs more than once")
}

func (e *HeaderFieldError) Unwrap() error { return e.Err }
