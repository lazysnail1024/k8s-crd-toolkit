package schemacompile

import "encoding/json"

func skipWS(b []byte, i int) int {
	n := len(b)
	for i < n {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func scanString(b []byte, i int) (end int, escaped bool, ok bool) {
	n := len(b)
	if i >= n || b[i] != '"' {
		return 0, false, false
	}
	i++
	for i < n {
		c := b[i]
		if c == '"' {
			return i + 1, escaped, true
		}
		if c == '\\' {
			escaped = true
			i++
			if i >= n {
				return 0, false, false
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= n {
					return 0, false, false
				}
				for j := 1; j <= 4; j++ {
					h := b[i+j]
					if !((h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F')) {
						return 0, false, false
					}
				}
				i += 5
			default:
				return 0, false, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false, false
		}
		i++
	}
	return 0, false, false
}

func decodeJSONString(b []byte, start, end int, escaped bool) (string, bool) {
	if !escaped {
		return string(b[start+1 : end-1]), true
	}
	var s string
	if err := json.Unmarshal(b[start:end], &s); err != nil {
		return "", false
	}
	return s, true
}

func scanNumber(b []byte, i int) (int, bool) {
	n := len(b)
	if i < n && b[i] == '-' {
		i++
	}
	if i >= n {
		return 0, false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, true
}

func scanValue(b []byte, i int, depth int) (start, end int, kind byte, ok bool) {
	if depth > 256 {
		return 0, 0, 0, false
	}
	i = skipWS(b, i)
	n := len(b)
	if i >= n {
		return 0, 0, 0, false
	}
	start = i
	switch b[i] {
	case '{':
		i = skipWS(b, i+1)
		if i < n && b[i] == '}' {
			return start, i + 1, '{', true
		}
		for {
			ke, _, ok := scanString(b, i)
			if !ok {
				return 0, 0, 0, false
			}
			i = skipWS(b, ke)
			if i >= n || b[i] != ':' {
				return 0, 0, 0, false
			}
			_, ve, _, ok := scanValue(b, i+1, depth+1)
			if !ok {
				return 0, 0, 0, false
			}
			i = skipWS(b, ve)
			if i >= n {
				return 0, 0, 0, false
			}
			if b[i] == ',' {
				i = skipWS(b, i+1)
				continue
			}
			if b[i] == '}' {
				return start, i + 1, '{', true
			}
			return 0, 0, 0, false
		}
	case '[':
		i = skipWS(b, i+1)
		if i < n && b[i] == ']' {
			return start, i + 1, '[', true
		}
		for {
			_, ve, _, ok := scanValue(b, i, depth+1)
			if !ok {
				return 0, 0, 0, false
			}
			i = skipWS(b, ve)
			if i >= n {
				return 0, 0, 0, false
			}
			if b[i] == ',' {
				i = skipWS(b, i+1)
				continue
			}
			if b[i] == ']' {
				return start, i + 1, '[', true
			}
			return 0, 0, 0, false
		}
	case '"':
		e, _, ok := scanString(b, i)
		return start, e, '"', ok
	case 't':
		if i+4 <= n && string(b[i:i+4]) == "true" {
			return start, i + 4, 't', true
		}
		return 0, 0, 0, false
	case 'f':
		if i+5 <= n && string(b[i:i+5]) == "false" {
			return start, i + 5, 'f', true
		}
		return 0, 0, 0, false
	case 'n':
		if i+4 <= n && string(b[i:i+4]) == "null" {
			return start, i + 4, 'n', true
		}
		return 0, 0, 0, false
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		e, ok := scanNumber(b, i)
		return start, e, '0', ok
	default:
		return 0, 0, 0, false
	}
}

func forEachObjectField(b []byte, start, end int, fn func(ks, ke int, kEsc bool, vs, ve int, vKind byte) bool) bool {
	i := skipWS(b, start+1)
	if i >= end {
		return false
	}
	if b[i] == '}' {
		return i+1 == end
	}
	for {
		ks := i
		ke, kEsc, ok := scanString(b, i)
		if !ok || ke >= end {
			return false
		}
		i = skipWS(b, ke)
		if i >= end || b[i] != ':' {
			return false
		}
		vs, ve, vk, ok := scanValue(b, i+1, 0)
		if !ok || ve >= end {
			return false
		}
		if !fn(ks, ke, kEsc, vs, ve, vk) {
			return false
		}
		i = skipWS(b, ve)
		if i >= end {
			return false
		}
		if b[i] == ',' {
			i = skipWS(b, i+1)
			continue
		}
		return b[i] == '}' && i+1 == end
	}
}

func forEachArrayElem(b []byte, start, end int, fn func(idx, vs, ve int, vKind byte) bool) bool {
	i := skipWS(b, start+1)
	if i >= end {
		return false
	}
	if b[i] == ']' {
		return i+1 == end
	}
	for idx := 0; ; idx++ {
		vs, ve, vk, ok := scanValue(b, i, 0)
		if !ok || ve >= end {
			return false
		}
		if !fn(idx, vs, ve, vk) {
			return false
		}
		i = skipWS(b, ve)
		if i >= end {
			return false
		}
		if b[i] == ',' {
			i = skipWS(b, i+1)
			continue
		}
		return b[i] == ']' && i+1 == end
	}
}
