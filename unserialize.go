package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
)

// ErrUnsupportedType is returned for PHP values bridge refuses to decode,
// such as objects (O:) and references (r:, R:). Refusing objects is
// deliberate: session payloads should never need them, and decoding them is
// a classic deserialization attack surface.
var ErrUnsupportedType = errors.New("bridge: unsupported PHP serialized type")

// Array is a decoded PHP array. Keys keep their PHP form: integer keys are
// int64, string keys are string. Order is preserved.
type Array struct {
	Keys   []any
	Values map[any]any
}

// Get returns the value for a string or integer key.
func (a *Array) Get(key any) (any, bool) {
	if a == nil {
		return nil, false
	}
	if i, ok := key.(int); ok {
		key = int64(i)
	}
	v, ok := a.Values[key]
	return v, ok
}

// Unserialize decodes PHP serialize() output: null, bool, int, float,
// string and (nested) arrays. Strings are returned as Go strings holding the
// original bytes; PHP string lengths are byte lengths, so multi-byte UTF-8
// is handled correctly.
func Unserialize(data []byte) (any, error) {
	d := &decoder{b: data}
	v, err := d.value()
	if err != nil {
		return nil, err
	}
	if d.i != len(d.b) {
		return nil, fmt.Errorf("bridge: trailing data at offset %d", d.i)
	}
	return v, nil
}

type decoder struct {
	b []byte
	i int
}

func (d *decoder) fail(msg string) error {
	return fmt.Errorf("bridge: unserialize: %s at offset %d", msg, d.i)
}

func (d *decoder) expect(c byte) error {
	if d.i >= len(d.b) || d.b[d.i] != c {
		return d.fail(fmt.Sprintf("expected %q", c))
	}
	d.i++
	return nil
}

func (d *decoder) until(c byte) (string, error) {
	j := bytes.IndexByte(d.b[d.i:], c)
	if j < 0 {
		return "", d.fail(fmt.Sprintf("missing %q", c))
	}
	s := string(d.b[d.i : d.i+j])
	d.i += j + 1
	return s, nil
}

func (d *decoder) value() (any, error) {
	if d.i+1 >= len(d.b) {
		return nil, d.fail("unexpected end")
	}
	t := d.b[d.i]
	if t == 'N' {
		d.i++
		return nil, d.expect(';')
	}
	d.i++
	if err := d.expect(':'); err != nil {
		return nil, err
	}
	switch t {
	case 'b':
		s, err := d.until(';')
		if err != nil {
			return nil, err
		}
		return s == "1", nil
	case 'i':
		s, err := d.until(';')
		if err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, d.fail("bad int")
		}
		return n, nil
	case 'd':
		s, err := d.until(';')
		if err != nil {
			return nil, err
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, d.fail("bad float")
		}
		return f, nil
	case 's':
		ls, err := d.until(':')
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(ls)
		if err != nil || n < 0 {
			return nil, d.fail("bad string length")
		}
		if err := d.expect('"'); err != nil {
			return nil, err
		}
		if d.i+n > len(d.b) {
			return nil, d.fail("string overflows input")
		}
		s := string(d.b[d.i : d.i+n])
		d.i += n
		if err := d.expect('"'); err != nil {
			return nil, err
		}
		return s, d.expect(';')
	case 'a':
		ns, err := d.until(':')
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(ns)
		if err != nil || n < 0 {
			return nil, d.fail("bad array length")
		}
		if err := d.expect('{'); err != nil {
			return nil, err
		}
		arr := &Array{Values: make(map[any]any, n)}
		for range n {
			k, err := d.value()
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, d.fail("array key must be int or string")
			}
			v, err := d.value()
			if err != nil {
				return nil, err
			}
			if _, dup := arr.Values[k]; !dup {
				arr.Keys = append(arr.Keys, k)
			}
			arr.Values[k] = v
		}
		return arr, d.expect('}')
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedType, t)
	}
}
