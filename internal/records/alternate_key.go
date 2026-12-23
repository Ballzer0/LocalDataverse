package records

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var ErrInvalidAlternateKey = errors.New("invalid or unsupported alternate key")

const MaxAlternateKeyFields = 16
const MaxAlternateKeyValueBytes = 4096

// AlternateKey is a parsed named string-key predicate. SQL identifiers
// must be resolved from the migration-owned catalog before execution.
type AlternateKey map[string]string

func ValidAlternateKeyValue(value string) bool {
	if len(value) > MaxAlternateKeyValueBytes || !utf8.ValidString(value) || strings.ContainsAny(value, "/<>*%&:\\?+") {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type CustomAlternateReader interface {
	CustomRecordByAlternateKey(context.Context, security.Principal, string, AlternateKey, map[string]bool) (Record, error)
}

// Update and delete resolve the alternate key within the mutation transaction.
// Update-only never inserts and returns the persisted primary GUID.
type CustomAlternateWriter interface {
	UpdateCustomRecordByAlternateKey(context.Context, security.Principal, string, AlternateKey, RecordUpdate, *string) (string, error)
	DeleteCustomRecordByAlternateKey(context.Context, security.Principal, string, AlternateKey, *string) error
}

// CustomAlternateConditionalCreator inserts only when the exact catalog key
// is absent. It returns the persisted primary GUID.
type CustomAlternateConditionalCreator interface {
	CreateCustomRecordByAlternateKeyIfAbsent(context.Context, security.Principal, string, AlternateKey, RecordUpdate) (string, error)
}

// CustomAlternateUpserter performs atomic insert or update against a
// migration-defined alternate key, returning the persisted primary GUID.
type CustomAlternateUpserter interface {
	UpsertCustomRecordByAlternateKey(context.Context, security.Principal, string, AlternateKey, RecordUpdate) (string, error)
}
