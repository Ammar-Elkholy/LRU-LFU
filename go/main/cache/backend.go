package cache

// BackendLatencyMS is the pretend delay of the slow data source, in milliseconds.
const BackendLatencyMS = 50

// Fetch is the pretend slow data source: the value of a key is "value-of-<key>".
func Fetch(key string) string {
	return "value-of-" + key
}
