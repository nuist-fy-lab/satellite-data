package central

import (
	"encoding/binary"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	geeWidth     = 1440
	geeHeight    = 721
	geeCapHeight = 120
	geeMaxBytes  = 16 << 20
)

// GEE returns a flat structured dtype with one numeric field and one mask
// per requested band. Parse only that subset of Python literals.
var (
	npyKey   = regexp.MustCompile(`^'(descr|shape|fortran_order)'\s*:\s*`)
	npyField = regexp.MustCompile(`^\(\s*'([a-zA-Z0-9_]+)'\s*,\s*'([<>|=]?[a-zA-Z][0-9]+)'\s*\)`)
	npyShape = regexp.MustCompile(fmt.Sprintf(`^\(\s*(721|120)\s*,\s*%d\s*,?\s*\)`, geeWidth))
)

// A clean HTTP EOF inside a header is a malformed payload. Preserve actual
// body errors (including unexpected EOF from net/http) for route accounting.
func readNPYPart(r io.Reader, buf []byte) error {
	for len(buf) > 0 {
		n, err := r.Read(buf)
		buf = buf[n:]
		if err == io.EOF {
			if len(buf) > 0 {
				return errGEEIncomplete
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func geeNPYSize(r io.Reader, bands []string, height int) (int64, error) {
	var prefix [12]byte
	if err := readNPYPart(r, prefix[:10]); err != nil {
		return 0, err
	}
	if string(prefix[:6]) != "\x93NUMPY" || prefix[7] != 0 {
		return 0, errGEEPayload
	}
	offset, n := 10, uint32(binary.LittleEndian.Uint16(prefix[8:]))
	switch prefix[6] {
	case 1:
	case 2, 3:
		if err := readNPYPart(r, prefix[10:]); err != nil {
			return 0, err
		}
		offset, n = 12, binary.LittleEndian.Uint32(prefix[8:])
	default:
		return 0, errGEEPayload
	}
	if n == 0 || n > 10000 {
		return 0, errGEEPayload
	}
	header := make([]byte, n)
	if err := readNPYPart(r, header); err != nil {
		return 0, err
	}
	if header[n-1] != '\n' {
		return 0, errGEEPayload
	}
	text := strings.TrimSpace(string(header))
	if strings.Contains(text, `"`) {
		if strings.Contains(text, "'") || strings.Count(text, `"`)%2 != 0 {
			return 0, errGEEPayload
		}
		text = strings.ReplaceAll(text, `"`, "'")
	}
	take := func(token string) bool {
		if !strings.HasPrefix(text, token) {
			return false
		}
		text = strings.TrimSpace(text[len(token):])
		return true
	}
	want := map[string]bool{}
	for _, band := range bands {
		want[band] = true
		want[band+"_valid"] = true
	}
	keys := map[string]bool{}
	size := 0
	if !take("{") {
		return 0, errGEEPayload
	}
	for !take("}") {
		k := npyKey.FindStringSubmatch(text)
		if k == nil || keys[k[1]] {
			return 0, errGEEPayload
		}
		keys[k[1]] = true
		take(k[0])
		switch k[1] {
		case "shape":
			if shape := npyShape.FindStringSubmatch(text); shape == nil || shape[1] != fmt.Sprint(height) || !take(shape[0]) {
				return 0, errGEEShape
			}
		case "fortran_order":
			if !take("False") && !take("True") {
				return 0, errGEEPayload
			}
		case "descr":
			if !take("[") {
				return 0, errGEEDtype
			}
			for !take("]") {
				f := npyField.FindStringSubmatch(text)
				if f == nil {
					return 0, errGEEDtype
				}
				take(f[0])
				if !want[f[1]] {
					return 0, errGEEBands
				}
				delete(want, f[1])
				switch strings.TrimLeft(f[2], "<>|=") {
				case "f4", "i4", "u4":
					size += 4
				case "f8", "i8", "u8":
					size += 8
				case "i2", "u2":
					size += 2
				case "i1", "u1", "b1":
					size++
				default:
					return 0, errGEEDtype
				}
				if !take(",") && !strings.HasPrefix(text, "]") {
					return 0, errGEEDtype
				}
			}
		}
		if !take(",") && !strings.HasPrefix(text, "}") {
			return 0, errGEEPayload
		}
	}
	if len(keys) != 3 || text != "" || size == 0 {
		return 0, errGEEPayload
	}
	if len(want) != 0 {
		return 0, errGEEBands
	}
	return int64(offset) + int64(n) + int64(size)*geeWidth*int64(height), nil
}
