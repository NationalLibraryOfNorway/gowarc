// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
)

// RepairCategory identifies a supported correction independently of its message.
type RepairCategory string

const (
	RepairLegacyChunkedDigest RepairCategory = "legacy-chunked-digest"
	RepairIncorrectDigests    RepairCategory = "incorrect-digests"
	RepairMissingDigests      RepairCategory = "missing-digests"
	RepairSyntax              RepairCategory = "syntax"
	RepairContentLength       RepairCategory = "content-length"
	RepairMissingRecordID     RepairCategory = "missing-record-id"
	RepairWarcFields          RepairCategory = "warc-fields"
)

// WithRepairReporting wraps corrections in RepairedError and reports optional
// field additions. By default existing repair options retain their original
// error types and adding optional digests is silent.
func WithRepairReporting() WarcRecordOption {
	return func(o *warcRecordOptions) { o.reportRepairs = true }
}

func correction(category RepairCategory, err error, field, before, after string) *RepairedError {
	return &RepairedError{Category: category, Err: err, Field: field, Original: before, Corrected: after}
}

func (o *warcRecordOptions) finding(action *RepairedError) error {
	if o.reportRepairs {
		return action
	}
	return action.Err
}

func (wr *warcRecord) addDigest(field, value string, validation []error) []error {
	wr.headers.Set(field, value)
	if wr.opts.reportRepairs {
		validation = append(validation, correction(RepairMissingDigests, fmt.Errorf("added %s", field), field, "", value))
	}
	return validation
}

// Both supported block edits operate on complete non-payload bytes (fields or
// an HTTP header ending at EOF). Stage all changes before touching the header.
func (o *warcRecordOptions) repairBlock(h *WarcFields, d *digest, before, after []byte, cause *RepairedError) ([]error, error) {
	if bytes.Equal(before, after) {
		return nil, nil
	}
	var changes []*RepairedError
	var findings []error
	if len(before) != len(after) && h.Has(ContentLength) {
		old, err := h.GetInt64(ContentLength)
		if err != nil || h.hasDuplicate(ContentLength) {
			return nil, errors.New("ambiguous block length")
		}
		if old != int64(len(after)) {
			changes = append(changes, correction(RepairContentLength, &ContentLengthError{Expected: old, Actual: int64(len(after))}, ContentLength, h.Get(ContentLength), strconv.Itoa(len(after))))
		}
	}
	if h.Has(WarcBlockDigest) {
		if h.hasDuplicate(WarcBlockDigest) {
			return nil, errors.New("ambiguous block digest")
		}
		original := h.Get(WarcBlockDigest)
		probe, err := newDigest(original, d.encoding)
		if err != nil {
			return nil, err
		}
		if probe.hash == "" {
			return nil, errors.New("missing block digest value")
		}
		_, _ = probe.Write(before)
		prior := probe.validateField(WarcBlockDigest)
		if prior != nil {
			if _, ok := prior.(*DigestError); !ok {
				return nil, prior
			}
		}
		probe.Reset()
		_, _ = probe.Write(after)
		if err := probe.validateField(WarcBlockDigest); err != nil {
			c := correction(RepairIncorrectDigests, fmt.Errorf("block: %w", err), WarcBlockDigest, original, probe.format())
			c.PreExisting = prior
			changes = append(changes, c)
			d.hash = d.encoding.encode(probe)
		} else if prior != nil {
			// The stored label already matches the repaired bytes. Keep evidence
			// of the original mismatch without claiming a label replacement.
			cause.PreExisting = prior
		}
	}
	for _, c := range changes {
		c.Dependent = true
		c.TriggeredBy = cause.Category
		h.Set(c.Field, c.Corrected)
		findings = append(findings, o.finding(c))
	}
	return findings, nil
}

// WithPreserveUnsupportedDigests retains unknown digest labels under ErrWarn
// and reports a HeaderFieldError. Computed digests use the default algorithm.
// A block repair requiring replacement of such a label still fails.
func WithPreserveUnsupportedDigests() WarcRecordOption {
	return func(o *warcRecordOptions) { o.keepUnknownDigests = true }
}
