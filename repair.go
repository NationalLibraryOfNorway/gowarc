// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"fmt"
)

// RepairCategory identifies a supported correction independently of its message.
type RepairCategory string

const (
	RepairIncorrectDigests RepairCategory = "incorrect-digests"
	RepairMissingDigests   RepairCategory = "missing-digests"
	RepairSyntax           RepairCategory = "syntax"
	RepairContentLength    RepairCategory = "content-length"
	RepairMissingRecordID  RepairCategory = "missing-record-id"
	RepairWarcFields       RepairCategory = "warc-fields"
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

// WithPreserveUnsupportedDigests retains unknown digest labels under ErrWarn
// and reports a HeaderFieldError. Computed digests use the default algorithm.
// A block repair requiring replacement of such a label still fails.
func WithPreserveUnsupportedDigests() WarcRecordOption {
	return func(o *warcRecordOptions) { o.keepUnknownDigests = true }
}
