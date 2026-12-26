package store

import (
	"fmt"
	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
)

// The destination is selected only from validated migration metadata, not
// from a request or inferred from the content of a textual database value.
type customReadCell struct {
	text    *string
	flag    *bool
	integer *int32
	bigint  *int64
	decimal *string
}

func (c *customReadCell) destination(kind string) any {
	switch kind {
	case "Decimal":
		return &c.decimal
	case "Boolean":
		return &c.flag
	case "BigInt":
		return &c.bigint
	case "Integer", "Picklist":
		return &c.integer
	default:
		return &c.text
	}
}

func (c customReadCell) value() (records.Scalar, error) {
	switch {
	case c.decimal != nil:
		d, ok := decimal.Parse(*c.decimal)
		if !ok || !d.FitsDataverse() {
			return records.Scalar{}, fmt.Errorf("invalid stored Decimal")
		}
		return records.DecimalValue(d), nil
	case c.flag != nil:
		return records.BooleanValue(*c.flag), nil
	case c.bigint != nil:
		return records.BigIntValue(*c.bigint), nil
	case c.integer != nil:
		return records.IntegerValue(*c.integer), nil
	case c.text != nil:
		return records.TextValue(*c.text), nil
	default:
		return records.Scalar{}, nil
	}
}
