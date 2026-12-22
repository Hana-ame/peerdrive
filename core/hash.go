package core

// ValidHash 报告 h 是否是合法的 sha256 hex：长度 64 且全部为 [0-9a-f]。
func ValidHash(h Hash) bool {
	if len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
