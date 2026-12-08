package cli

// NormalizeTargetURL exports normalizeTargetURL for external test packages.
func NormalizeTargetURL(raw string) (string, error) {
	return normalizeTargetURL(raw)
}
