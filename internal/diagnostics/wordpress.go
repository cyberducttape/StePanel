package diagnostics

// WordPressObservation is a versioned report of what tenant-controlled
// WP-CLI emitted. It is not independent verification of database state and
// must never alone authorize a repair or other destructive operation.
type WordPressObservation struct {
	Version  int    `json:"version"`
	Source   string `json:"source"`
	Category string `json:"category"`
}

func TenantWordPress(category string) *WordPressObservation {
	return &WordPressObservation{Version: 1, Source: "tenant_wpcli", Category: category}
}

func (o *WordPressObservation) ValidFor(category string) bool {
	return o != nil && o.Version == 1 && o.Source == "tenant_wpcli" && o.Category == category
}
