package domain

import "regexp"

const MaxTokenModels = 1000

var tokenModelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$`)

// ValidModelName intentionally matches the model identifiers accepted by routes.
func ValidModelName(name string) bool { return tokenModelName.MatchString(name) }
