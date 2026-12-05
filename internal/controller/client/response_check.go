package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"

	strictjson "sigs.k8s.io/json"
)

var (
	errMalformedResponse    = errors.New("malformed controller response")
	errDuplicateResponseKey = errors.New("duplicate controller response field")
	errNoncanonicalResponse = errors.New("controller response has a noncanonical field name")
	errResponseNotArray     = errors.New("expected an array")
)

// safety: matches encoding/json's nesting limit, so a reply it would refuse never passes here.
const maxResponseDepth = 10000

type responseCheck struct {
	hasError bool
	fieldErr error
}

func checkResponse(data []byte, typ reflect.Type) (responseCheck, error) {
	if typ == nil {
		typ = reflect.TypeFor[struct{}]()
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return responseCheck{}, ErrResponseNotObject
	}
	s := responseScanner{data: data}
	duplicate, err := s.object(responsePlanFor(typ, true))
	if errors.Is(err, errMalformedResponse) {
		return responseCheck{}, err
	}
	if s.skipSpace(); s.pos != len(data) {
		return responseCheck{}, errMalformedResponse
	}
	if duplicate {
		return responseCheck{}, errDuplicateResponseKey
	}
	return responseCheck{hasError: s.sawError, fieldErr: err}, nil
}

type responseShape uint8

const (
	shapeAny responseShape = iota
	shapeInner
	shapePointer
	shapeStruct
	shapeMap
	shapeArray
)

type responsePlan struct {
	shape responseShape
	// safety: reflect.Invalid accepts null; any other kind refuses it by name.
	nullKind reflect.Kind
	// safety: closed rejects any unknown JSON member instead of skipping it.
	closed bool
	elem   *responsePlan
	fields []responseField
	byName map[string]responseName
	// perf: folded indexes ASCII names by lowercase; nil sends every key through EqualFold.
	folded map[string][]int
}

type responseField struct {
	name     string
	optional bool
	plan     *responsePlan
}

type responseName struct {
	fields []int
	folds  []int
}

type responsePlanKey struct {
	typ reflect.Type
	// safety: a top-level reply's fields are judged even when its type decodes itself.
	object bool
	closed bool
}

var (
	responsePlanMu sync.Mutex
	responsePlans  sync.Map
)

func responsePlanFor(typ reflect.Type, object bool) *responsePlan {
	key := responsePlanKey{typ: typ, object: object}
	if plan, ok := responsePlans.Load(key); ok {
		return plan.(*responsePlan)
	}
	responsePlanMu.Lock()
	defer responsePlanMu.Unlock()
	building := map[responsePlanKey]*responsePlan{}
	plan := buildResponsePlan(key, building)
	for key, built := range building {
		responsePlans.Store(key, built)
	}
	return plan
}

func buildResponsePlan(key responsePlanKey, building map[responsePlanKey]*responsePlan) *responsePlan {
	if plan, ok := responsePlans.Load(key); ok {
		return plan.(*responsePlan)
	}
	if plan, ok := building[key]; ok {
		return plan
	}
	plan := &responsePlan{}
	building[key] = plan
	typ := key.typ
	if key.object {
		plan.setFields(typ, building)
		return plan
	}
	switch typ {
	case reflect.TypeFor[json.RawMessage]():
		return plan
	case reflect.TypeFor[apierr.Error](), reflect.TypeFor[*apierr.Error]():
		plan.shape = shapeInner
		return plan
	}
	switch typ.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
	default:
		plan.nullKind = typ.Kind()
	}
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		return plan
	}
	switch typ.Kind() {
	case reflect.Pointer:
		plan.shape = shapePointer
		plan.elem = buildResponsePlan(responsePlanKey{typ: typ.Elem(), closed: key.closed}, building)
	case reflect.Struct:
		plan.closed = key.closed || typ == reflect.TypeFor[controllerwire.LauncherActivatedWorkV1]()
		plan.setFields(typ, building)
	case reflect.Map:
		plan.shape = shapeMap
		plan.elem = buildResponsePlan(responsePlanKey{typ: typ.Elem(), closed: key.closed}, building)
	case reflect.Slice, reflect.Array:
		// safety: byte slices use encoding/json's base64 string representation.
		if typ.Elem().Kind() != reflect.Uint8 {
			plan.shape = shapeArray
			plan.elem = buildResponsePlan(responsePlanKey{typ: typ.Elem(), closed: key.closed}, building)
		}
	}
	return plan
}

func (p *responsePlan) setFields(typ reflect.Type, building map[responsePlanKey]*responsePlan) {
	p.shape = shapeStruct
	p.appendFields(typ, building)
	p.byName = make(map[string]responseName, len(p.fields))
	ascii := true
	for i, field := range p.fields {
		name := p.byName[field.name]
		name.fields = append(name.fields, i)
		p.byName[field.name] = name
		ascii = ascii && isASCII(field.name)
	}
	for key, name := range p.byName {
		for i, field := range p.fields {
			if field.name != key && strings.EqualFold(field.name, key) {
				name.folds = append(name.folds, i)
			}
		}
		p.byName[key] = name
	}
	if ascii {
		p.folded = make(map[string][]int, len(p.fields))
		for i, field := range p.fields {
			lower := strings.ToLower(field.name)
			p.folded[lower] = append(p.folded[lower], i)
		}
	}
}

func (p *responsePlan) appendFields(typ reflect.Type, building map[responsePlanKey]*responsePlan) {
	for f := range typ.Fields() {
		name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" {
			p.appendFields(f.Type, building)
			continue
		}
		if name == "-" || !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fieldPlan := buildResponsePlan(responsePlanKey{typ: f.Type, closed: p.closed}, building)
		if typ == reflect.TypeFor[controllerwire.LauncherSyncResponse]() && name == "activated_v1" {
			copied := *fieldPlan
			copied.nullKind = reflect.Slice
			fieldPlan = &copied
		}
		p.fields = append(p.fields, responseField{
			name:     name,
			optional: strings.Contains(options, "omitempty") || strings.Contains(options, "omitzero") || typ == reflect.TypeFor[runspec.Display]() && name == "proof_eligible",
			plan:     fieldPlan,
		})
	}
}

var anyResponse = &responsePlan{}

const (
	markPresent uint8 = 1 << iota
	markNoncanonical
)

// safety: syntax errors abort the whole scan, while contract errors resolve per level in
// field declaration order, so the first finding matches a field-by-field check of a parsed reply.
type responseScanner struct {
	data     []byte
	pos      int
	depth    int
	sawError bool
	// perf: field marks and unmatched keys of every open object share two stacks instead of per-level maps.
	marks []uint8
	keys  [][]byte
	lower []byte
}

func (s *responseScanner) value(p *responsePlan) error {
	s.skipSpace()
	if s.pos >= len(s.data) {
		return errMalformedResponse
	}
	if p.shape == shapeInner {
		start := s.pos
		if err := s.skip(); err != nil {
			return err
		}
		_, err := apierr.DecodeInner(s.data[start:s.pos]) //nolint:errcheck // The decoded error is the reply's value, not a failure.
		return err
	}
	c := s.data[s.pos]
	if c == 'n' {
		if err := s.literal("null"); err != nil {
			return err
		}
		if p.nullKind != reflect.Invalid {
			return fmt.Errorf("null is not a %s", p.nullKind)
		}
		return nil
	}
	switch p.shape {
	case shapePointer:
		return s.value(p.elem)
	case shapeStruct:
		if c != '{' {
			return s.mismatch(ErrResponseNotObject)
		}
		duplicate, err := s.object(p)
		if duplicate && !errors.Is(err, errMalformedResponse) {
			return errDuplicateResponseKey
		}
		return err
	case shapeMap:
		if c != '{' {
			return s.mismatch(ErrResponseNotObject)
		}
		return s.mapObject(p.elem)
	case shapeArray:
		if c != '[' {
			return s.mismatch(errResponseNotArray)
		}
		return s.array(p.elem)
	}
	return s.skip()
}

func (s *responseScanner) mismatch(err error) error {
	if skipErr := s.skip(); skipErr != nil {
		return skipErr
	}
	return err
}

func (s *responseScanner) object(p *responsePlan) (duplicate bool, err error) {
	if err := s.enter(); err != nil {
		return false, err
	}
	marks := len(s.marks)
	s.marks = append(s.marks, make([]uint8, len(p.fields))...)
	seen := responseKeySet{base: len(s.keys)}
	failedField, failed := len(p.fields), error(nil)
	var unexpected error
	for first := true; ; first = false {
		key, more, err := s.member(first, true)
		if err != nil {
			return false, err
		}
		if !more {
			break
		}
		if s.depth == 1 && string(key) == "error" {
			s.sawError = true
		}
		name, known := p.byName[string(key)]
		if known {
			duplicate = duplicate || s.marks[marks+name.fields[0]]&markPresent != 0
			for _, i := range name.fields {
				s.marks[marks+i] |= markPresent
			}
			for _, i := range name.folds {
				s.marks[marks+i] |= markNoncanonical
			}
		} else {
			duplicate = s.repeated(&seen, key) || duplicate
			s.markFolds(p, marks, key)
		}
		switch {
		case !known:
			s.skipSpace()
			err = s.skip()
			if p.closed && !errors.Is(err, errMalformedResponse) && unexpected == nil {
				unexpected = &apierr.Error{Code: apierr.ProtocolError, Message: fmt.Sprintf("controller response contains unexpected field %q", string(key))}
			}
		case len(name.fields) == 1:
			i := name.fields[0]
			if err = s.value(p.fields[i].plan); err != nil && !errors.Is(err, errMalformedResponse) && i < failedField {
				failedField, failed = i, err
			}
		default:
			// safety: an embedded struct can repeat a name, and each field judges the value by its own type.
			s.skipSpace()
			start := s.pos
			if err = s.skip(); err != nil {
				break
			}
			for _, i := range name.fields {
				sub := responseScanner{data: s.data[:s.pos], pos: start, depth: s.depth}
				if fieldErr := sub.value(p.fields[i].plan); fieldErr != nil && i < failedField {
					failedField, failed = i, fieldErr
				}
			}
		}
		if errors.Is(err, errMalformedResponse) {
			return false, err
		}
	}
	s.depth--
	if !duplicate {
		err = p.fieldError(s.marks[marks:], failedField, failed)
		if err == nil {
			err = unexpected
		}
	}
	s.marks, s.keys = s.marks[:marks], s.keys[:seen.base]
	return duplicate, err
}

func (p *responsePlan) fieldError(marks []uint8, failedField int, failed error) error {
	for i, field := range p.fields {
		switch mark := marks[i]; {
		case mark&markNoncanonical != 0:
			return errNoncanonicalResponse
		case mark&markPresent == 0 && field.optional:
		case mark&markPresent == 0:
			return fmt.Errorf("controller response is missing %s", field.name)
		case i == failedField:
			return fmt.Errorf("controller response field %s: %w", field.name, failed)
		}
	}
	return nil
}

func (s *responseScanner) markFolds(p *responsePlan, marks int, key []byte) {
	if p.folded != nil && isASCII(key) {
		s.lower = append(s.lower[:0], key...)
		for i, c := range s.lower {
			if 'A' <= c && c <= 'Z' {
				s.lower[i] = c + 'a' - 'A'
			}
		}
		for _, i := range p.folded[string(s.lower)] {
			s.marks[marks+i] |= markNoncanonical
		}
		return
	}
	text := string(key)
	for i, field := range p.fields {
		if strings.EqualFold(text, field.name) {
			s.marks[marks+i] |= markNoncanonical
		}
	}
}

func (s *responseScanner) mapObject(elem *responsePlan) error {
	if err := s.enter(); err != nil {
		return err
	}
	seen := responseKeySet{base: len(s.keys)}
	duplicate, failed := false, error(nil)
	for first := true; ; first = false {
		key, more, err := s.member(first, true)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		duplicate = s.repeated(&seen, key) || duplicate
		if err := s.value(elem); errors.Is(err, errMalformedResponse) {
			return err
		} else if err != nil && failed == nil {
			failed = err
		}
	}
	s.depth--
	s.keys = s.keys[:seen.base]
	if duplicate {
		return errDuplicateResponseKey
	}
	return failed
}

func (s *responseScanner) array(elem *responsePlan) error {
	if err := s.enter(); err != nil {
		return err
	}
	var failed error
	if s.skipSpace(); s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		s.depth--
		return nil
	}
	for {
		if err := s.value(elem); errors.Is(err, errMalformedResponse) {
			return err
		} else if err != nil && failed == nil {
			failed = err
		}
		if s.skipSpace(); s.pos >= len(s.data) {
			return errMalformedResponse
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			s.depth--
			return failed
		default:
			return errMalformedResponse
		}
	}
}

type responseKeySet struct {
	base int
	set  map[string]struct{}
}

// perf: a level scans its few unmatched keys linearly and hashes them only once they grow.
const responseKeyScanLimit = 32

func (s *responseScanner) repeated(seen *responseKeySet, key []byte) bool {
	if seen.set != nil {
		if _, ok := seen.set[string(key)]; ok {
			return true
		}
		seen.set[string(key)] = struct{}{}
		return false
	}
	for _, prior := range s.keys[seen.base:] {
		if bytes.Equal(prior, key) {
			return true
		}
	}
	s.keys = append(s.keys, key)
	if len(s.keys)-seen.base > responseKeyScanLimit {
		seen.set = make(map[string]struct{}, 2*responseKeyScanLimit)
		for _, prior := range s.keys[seen.base:] {
			seen.set[string(prior)] = struct{}{}
		}
	}
	return false
}

func (s *responseScanner) member(first, decode bool) (key []byte, more bool, err error) {
	if s.skipSpace(); s.pos >= len(s.data) {
		return nil, false, errMalformedResponse
	}
	switch c := s.data[s.pos]; {
	case c == '}':
		s.pos++
		return nil, false, nil
	case !first && c != ',':
		return nil, false, errMalformedResponse
	case !first:
		s.pos++
		s.skipSpace()
	}
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return nil, false, errMalformedResponse
	}
	start := s.pos
	plain, err := s.str()
	if err != nil {
		return nil, false, err
	}
	switch {
	case !decode:
	case plain:
		key = s.data[start+1 : s.pos-1]
	default:
		// safety: escaped or non-ASCII keys unquote exactly as the strict decoder does, invalid UTF-8 included.
		var text string
		if strictjson.UnmarshalCaseSensitivePreserveInts(s.data[start:s.pos], &text) != nil {
			return nil, false, errMalformedResponse
		}
		key = []byte(text)
	}
	if s.skipSpace(); s.pos >= len(s.data) || s.data[s.pos] != ':' {
		return nil, false, errMalformedResponse
	}
	s.pos++
	return key, true, nil
}

func (s *responseScanner) enter() error {
	s.depth++
	if s.depth > maxResponseDepth {
		return errMalformedResponse
	}
	s.pos++
	return nil
}

func (s *responseScanner) skip() error {
	if s.pos >= len(s.data) {
		return errMalformedResponse
	}
	switch c := s.data[s.pos]; {
	case c == '{':
		if err := s.enter(); err != nil {
			return err
		}
		for first := true; ; first = false {
			_, more, err := s.member(first, false)
			if err != nil {
				return err
			}
			if !more {
				break
			}
			s.skipSpace()
			if err := s.skip(); err != nil {
				return err
			}
		}
		s.depth--
		return nil
	case c == '[':
		return s.array(anyResponse)
	case c == '"':
		_, err := s.str()
		return err
	case c == 't':
		return s.literal("true")
	case c == 'f':
		return s.literal("false")
	case c == 'n':
		return s.literal("null")
	case c == '-' || '0' <= c && c <= '9':
		return s.number()
	}
	return errMalformedResponse
}

func (s *responseScanner) str() (plain bool, err error) {
	plain = true
	for s.pos++; s.pos < len(s.data); {
		c := s.data[s.pos]
		switch {
		case c == '"':
			s.pos++
			return plain, nil
		case c == '\\':
			plain = false
			if s.pos+1 >= len(s.data) {
				return false, errMalformedResponse
			}
			switch s.data[s.pos+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				s.pos += 2
			case 'u':
				if s.pos+6 > len(s.data) {
					return false, errMalformedResponse
				}
				for _, h := range s.data[s.pos+2 : s.pos+6] {
					if !('0' <= h && h <= '9' || 'a' <= h && h <= 'f' || 'A' <= h && h <= 'F') {
						return false, errMalformedResponse
					}
				}
				s.pos += 6
			default:
				return false, errMalformedResponse
			}
		case c < 0x20:
			return false, errMalformedResponse
		default:
			plain = plain && c < 0x80
			s.pos++
		}
	}
	return false, errMalformedResponse
}

func (s *responseScanner) number() error {
	if s.data[s.pos] == '-' {
		s.pos++
	}
	switch {
	case s.pos < len(s.data) && s.data[s.pos] == '0':
		s.pos++
	case s.digits() == 0:
		return errMalformedResponse
	}
	if s.pos < len(s.data) && s.data[s.pos] == '.' {
		s.pos++
		if s.digits() == 0 {
			return errMalformedResponse
		}
	}
	if s.pos < len(s.data) && (s.data[s.pos] == 'e' || s.data[s.pos] == 'E') {
		s.pos++
		if s.pos < len(s.data) && (s.data[s.pos] == '+' || s.data[s.pos] == '-') {
			s.pos++
		}
		if s.digits() == 0 {
			return errMalformedResponse
		}
	}
	return nil
}

func (s *responseScanner) digits() int {
	start := s.pos
	for s.pos < len(s.data) && '0' <= s.data[s.pos] && s.data[s.pos] <= '9' {
		s.pos++
	}
	return s.pos - start
}

func (s *responseScanner) literal(word string) error {
	if !bytes.HasPrefix(s.data[s.pos:], []byte(word)) {
		return errMalformedResponse
	}
	s.pos += len(word)
	return nil
}

func (s *responseScanner) skipSpace() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

func isASCII[T string | []byte](text T) bool {
	for i := 0; i < len(text); i++ {
		if text[i] >= 0x80 {
			return false
		}
	}
	return true
}
