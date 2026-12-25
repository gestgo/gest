package core

// Loader loads configuration from various sources.
type Loader interface {
	// Load reads config from source and fills dst, a pointer to a struct.
	Load(dst any) error
}
