package flaps

import "regexp"

// InvalidNameMessage is Fly's message for an app name it does not take.
const InvalidNameMessage = "Name may only contain numbers, lowercase letters and dashes"

// appName is Fly's alphabet for app names, held to a DNS label, since the name
// is one in <app>.fly.dev.
var appName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidAppName reports whether name can name an app.
func ValidAppName(name string) bool { return appName.MatchString(name) }
