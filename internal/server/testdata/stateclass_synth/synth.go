package synth

import (
	"errors"
	"regexp"

	"github.com/njdaniel/conch/pkg/schema"
)

var ErrSentinel = errors.New("sentinel")

var re = regexp.MustCompile(`x`)

var schemaErr = schema.Error{Code: "x"}

var counter int

var hook = func() {}

func init() { hook = nil }
