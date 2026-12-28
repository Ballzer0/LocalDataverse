package api

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
)

const maxCustomFilterNesting = 8

// The last capture excludes the delimiter; the parser consumes that
// delimiter separately. Doubled quotes represent one quote in an OData string.
var customStringFunctionPrefix = regexp.MustCompile(`^(contains|startswith|endswith)\( *([a-z][a-z0-9_]{0,62}) *, *('(?:[^']|'')*') *\)`)

// Named arguments may appear in either order. An alias is a distinct token,
// not text to interpolate into the filter expression. Literal values from
// either source must pass the same anchored, argument-specific validation.
const choiceParameterAlias = `@[A-Za-z_][A-Za-z0-9_]{0,62}`
const choicePropertyLiteral = `'[a-z][a-z0-9_]{0,62}'`
const choiceInt32Token = `-?[0-9]{1,10}`
const choiceValuesLiteral = `\[ *'` + choiceInt32Token + `' *\]`

var customAliasName = regexp.MustCompile(`^` + choiceParameterAlias + `$`)
var customChoicePropertyLiteral = regexp.MustCompile(`^` + choicePropertyLiteral + `$`)
var customChoiceValuesLiteral = regexp.MustCompile(`^\[ *'(` + choiceInt32Token + `)' *\]$`)

const choiceFunctionName = `^Microsoft\.Dynamics\.CRM\.(ContainValues|DoesNotContainValues)\( *`
const choicePropertyArgument = `PropertyName *= *(` + choicePropertyLiteral + `|` + choiceParameterAlias + `)`

// The signed Int32 is extracted in a separate validation step; the
// function pattern captures only the complete argument tokens.
const choiceValuesArgument = `PropertyValues *= *(` + choiceValuesLiteral + `|` + choiceParameterAlias + `)`

var customChoiceFunctionPrefix = regexp.MustCompile(choiceFunctionName + choicePropertyArgument + ` *, *` + choiceValuesArgument + ` *\)`)
var customChoiceFunctionReversePrefix = regexp.MustCompile(choiceFunctionName + choiceValuesArgument + ` *, *` + choicePropertyArgument + ` *\)`)

func (p *customFilterParser) resolveChoiceArgument(token string) (string, bool) {
	if !strings.HasPrefix(token, "@") {
		return token, true
	}
	value, ok := p.aliases[token]
	if !ok {
		return "", false
	}
	p.usedAliases[token] = true
	return value, true
}

func (p *customFilterParser) choiceFunctionOperand() (records.FilterOperator, records.ComparisonFilter, int, bool) {
	m := customChoiceFunctionPrefix.FindStringSubmatch(p.rest)
	if m == nil {
		m = customChoiceFunctionReversePrefix.FindStringSubmatch(p.rest)
		if m == nil {
			return 0, records.ComparisonFilter{}, 0, false
		}
		m[2], m[3] = m[3], m[2]
	}
	property, ok := p.resolveChoiceArgument(m[2])
	if !ok || !customChoicePropertyLiteral.MatchString(property) {
		return 0, records.ComparisonFilter{}, 0, false
	}
	values, ok := p.resolveChoiceArgument(m[3])
	if !ok {
		return 0, records.ComparisonFilter{}, 0, false
	}
	match := customChoiceValuesLiteral.FindStringSubmatch(values)
	if match == nil {
		return 0, records.ComparisonFilter{}, 0, false
	}
	n, err := strconv.ParseInt(match[1], 10, 32)
	if err != nil || strconv.FormatInt(n, 10) != match[1] {
		return 0, records.ComparisonFilter{}, 0, false
	}
	op := records.FilterContainValues
	if m[1] == "DoesNotContainValues" {
		op = records.FilterDoesNotContainValues
	}
	return op, records.ComparisonFilter{Field: property[1 : len(property)-1], Kind: records.IntegerLiteral, Value: match[1]}, len(m[0]), true
}

var customComparisonPrefix = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62}|_[a-z][a-z0-9_]{0,62}_value) +(eq|ne|gt|ge|lt|le) +('(?:[^']|'')*'|null|true|false|[0-9]{4}-[0-9]{2}-[0-9]{2}(?:T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-][0-9]{2}:[0-9]{2}))?|[+-]?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|[0-9a-fA-F-]+)(?:$|[ )])`)

type customFilterParser struct {
	rest        string
	terms       int
	negations   int
	aliases     map[string]string
	usedAliases map[string]bool
}

func parseCustomFilter(text string) (*records.FilterExpression, bool) {
	return parseCustomFilterWithAliases(text, nil)
}

func parseCustomFilterWithAliases(text string, aliases map[string]string) (*records.FilterExpression, bool) {
	p := &customFilterParser{rest: text, aliases: aliases, usedAliases: make(map[string]bool)}
	expr := p.parseOr(0)
	// Only aliases actually consumed by supported predicates are allowed.
	return expr, expr != nil && strings.Trim(p.rest, " ") == "" && len(p.usedAliases) == len(aliases)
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
	if suffix, ok := strings.CutPrefix(p.rest, "not "); ok {
		if depth >= maxCustomFilterNesting || p.negations >= records.MaxCustomFilterNegations {
			return nil
		}
		p.rest = strings.TrimLeft(suffix, " ")
		// A comparison must be bracketed: "not (field eq value)".
		if !strings.HasPrefix(p.rest, "(") && !strings.HasPrefix(p.rest, "not ") && !customStringFunctionPrefix.MatchString(p.rest) &&
			!customChoiceFunctionPrefix.MatchString(p.rest) && !customChoiceFunctionReversePrefix.MatchString(p.rest) {
			return nil
		}
		p.negations++
		child := p.parseTerm(depth + 1)
		if child == nil {
			return nil
		}
		return &records.FilterExpression{Op: records.FilterNot, Left: child}
	}
	if strings.HasPrefix(p.rest, "(") {
		if depth >= maxCustomFilterNesting {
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
	if p.terms >= records.MaxCustomFilterTerms {
		return nil
	}
	if op, f, n, ok := p.choiceFunctionOperand(); ok {
		p.rest = p.rest[n:]
		p.terms++
		return &records.FilterExpression{Op: op, Comparison: f}
	}
	if m := customStringFunctionPrefix.FindStringSubmatchIndex(p.rest); m != nil {
		value := p.rest[m[6]:m[7]]
		if strings.ContainsRune(value, 0) {
			return nil
		}
		var op records.FilterOperator
		switch p.rest[m[2]:m[3]] {
		case "contains":
			op = records.FilterContains
		case "startswith":
			op = records.FilterStartsWith
		case "endswith":
			op = records.FilterEndsWith
		}
		f := records.ComparisonFilter{
			Field: p.rest[m[4]:m[5]], Kind: records.StringLiteral,
			Value: strings.ReplaceAll(value[1:len(value)-1], "''", "'"),
		}
		p.rest = p.rest[m[1]:]
		p.terms++
		return &records.FilterExpression{Op: op, Comparison: f}
	}
	m := customComparisonPrefix.FindStringSubmatchIndex(p.rest)
	if m == nil {
		return nil
	}
	f := records.ComparisonFilter{Field: p.rest[m[2]:m[3]]}
	var op records.FilterOperator
	switch p.rest[m[4]:m[5]] {
	case "eq":
		op = records.FilterEqual
	case "ne":
		op = records.FilterNotEqual
	case "gt":
		op = records.FilterGreaterThan
	case "ge":
		op = records.FilterGreaterOrEqual
	case "lt":
		op = records.FilterLessThan
	case "le":
		op = records.FilterLessOrEqual
	default:
		return nil
	}
	value := p.rest[m[6]:m[7]]
	switch {
	case value == "true" || value == "false":
		f.Kind, f.Value = records.BooleanLiteral, value
	case value == "null":
		f.Kind = records.NullLiteral
	case validDateLiteral(value):
		f.Kind, f.Value = records.DateLiteral, value
	case validDateTimeLiteral(value):
		f.Kind, f.Value = records.DateTimeOffsetLiteral, value
	case guid.MatchString(value):
		f.Kind, f.Value = records.GUIDLiteral, strings.ToLower(value)
	case strings.HasPrefix(value, "'") && !strings.ContainsRune(value, 0):
		f.Kind, f.Value = records.StringLiteral, strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	default:
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			d, ok := decimal.Parse(value)
			if ok && strings.Contains(value, ".") {
				f.Kind, f.Value = records.DecimalLiteral, d.String()
			} else {
				// Keep exponent and wider fractional literals separate; only Double can resolve them.
				n, err := strconv.ParseFloat(value, 64)
				if len(value) > 64 || err != nil || math.IsInf(n, 0) || math.IsNaN(n) || !strings.ContainsAny(value, ".eE") {
					return nil
				}
				f.Kind, f.Value = records.DoubleLiteral, value
			}
		} else {
			f.Kind, f.Value = records.IntegerLiteral, strconv.FormatInt(parsed, 10)
		}
	}
	p.rest = p.rest[m[7]:]
	p.terms++
	return &records.FilterExpression{Op: op, Comparison: f}
}

func validDateLiteral(value string) bool     { _, ok := temporal.ParseDate(value); return ok }
func validDateTimeLiteral(value string) bool { _, ok := temporal.ParseOffset(value); return ok }
