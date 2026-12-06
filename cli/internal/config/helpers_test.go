package config

import "o3/internal/descriptor"

func policies(allowed []string) descriptor.Policies {
	return descriptor.Policies{AllowedRegistries: allowed}
}
