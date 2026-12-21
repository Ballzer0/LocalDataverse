package api

import (
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

const maxCustomFilterGroupDepth = 8

// The last capture excludes the delimiter; the parser consumes that
// delimiter separately. Doubled quotes represent one quote in an OData string.
var customComparisonPrefix = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62}) +(eq|ne) +('(?:[^']|'')*'|null|[0-9a-fA-F-]+)(?:$|[ )])`)

type customFilterParser struct {
	rest  string
	terms int
}

func parseCustomFilter(text string) (*records.FilterExpression, bool) {
	p := &customFilterParser{rest: text}
	expr := p.parseOr(0)
	return expr, expr != nil && strings.Trim(p.rest, " ") == ""
}

func (p *customFilterParser) take(op string) bool {
	rest := strings.TrimLeft(p.rest, " ")
	if len(rest) == len(p.rest) || !strings.HasPrefix(rest, op+" ") {
		return false
	}
	p.rest = rest[len(op)+1:]
	return true
}

func (p *customFilterParser) parseOr(depth int) *records.FilterExpression {
	left := p.parseAnd(depth)
	for left != nil && p.take("or") {
		right := p.parseAnd(depth)
		if right == nil {
			return nil
		}
		left = &records.FilterExpression{Op: records.FilterOr, Left: left, Right: right}
	}
	return left
}

func (p *customFilterParser) parseAnd(depth int) *records.FilterExpression {
	left := p.parseTerm(depth)
	for left != nil && p.take("and") {
		right := p.parseTerm(depth)
		if right == nil {
			return nil
		}
		left = &records.FilterExpression{Op: records.FilterAnd, Left: left, Right: right}
	}
	return left
}

func (p *customFilterParser) parseTerm(depth int) *records.FilterExpression {
	p.rest = strings.TrimLeft(p.rest, " ")
	if strings.HasPrefix(p.rest, "(") {
		if depth >= maxCustomFilterGroupDepth {
			return nil
		}
		p.rest = p.rest[1:]
		inner := p.parseOr(depth + 1)
		rest := strings.TrimLeft(p.rest, " ")
		if inner == nil || !strings.HasPrefix(rest, ")") {
			return nil
		}
		p.rest = rest[1:]
		return inner
	}
	m := customComparisonPrefix.FindStringSubmatchIndex(p.rest)
	if m == nil || p.terms >= records.MaxCustomFilterTerms {
		return nil
	}
	f := records.ComparisonFilter{Field: p.rest[m[2]:m[3]]}
	op := records.FilterEqual
	if p.rest[m[4]:m[5]] == "ne" {
		op = records.FilterNotEqual
	}
	value := p.rest[m[6]:m[7]]
	switch {
	case value == "null":
		f.Kind = records.NullLiteral
	case guid.MatchString(value):
		f.Kind, f.Value = records.GUIDLiteral, strings.ToLower(value)
	case strings.HasPrefix(value, "'") && !strings.ContainsRune(value, 0):
		f.Kind, f.Value = records.StringLiteral, strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	default:
		return nil
	}
	p.rest = p.rest[m[7]:]
	p.terms++
	return &records.FilterExpression{Op: op, Comparison: f}
}
