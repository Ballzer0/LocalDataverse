package store

import (
	"fmt"
	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
	"github.com/jackc/pgx/v5/pgtype"
)

// The destination is selected only from validated migration metadata, not
// from a request or inferred from the content of a textual database value.
type customReadCell struct {
	text    *string
	flag    *bool
	integer *int32
	bigint  *int64
	decimal *string
	date    pgtype.Date
	instant pgtype.Timestamptz
	wall    pgtype.Timestamp
}

func (c *customReadCell) destination(kind string) any {
	switch kind {
	case temporal.DateOnly:
		return &c.date
	case temporal.UserLocal:
		return &c.instant
	case temporal.TimeZoneIndependent:
		return &c.wall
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
	case c.date.Valid:
		if c.date.InfinityModifier != pgtype.Finite {
			return records.Scalar{}, fmt.Errorf("invalid stored date")
		}
		value, ok := temporal.Canonical(temporal.DateOnly, c.date.Time)
		if !ok {
			return records.Scalar{}, fmt.Errorf("invalid stored date")
		}
		return records.DateValue(value), nil
	case c.instant.Valid:
		if c.instant.InfinityModifier != pgtype.Finite {
			return records.Scalar{}, fmt.Errorf("invalid stored instant")
		}
		value, ok := temporal.Canonical(temporal.UserLocal, c.instant.Time)
		if !ok {
			return records.Scalar{}, fmt.Errorf("invalid stored instant")
		}
		return records.DateTimeOffsetValue(value), nil
	case c.wall.Valid:
		if c.wall.InfinityModifier != pgtype.Finite {
			return records.Scalar{}, fmt.Errorf("invalid stored wall time")
		}
		value, ok := temporal.Canonical(temporal.TimeZoneIndependent, c.wall.Time)
		if !ok {
			return records.Scalar{}, fmt.Errorf("invalid stored wall time")
		}
		return records.DateTimeOffsetValue(value), nil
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
