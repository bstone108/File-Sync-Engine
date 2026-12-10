//go:build !linux

package foldershare

func classifyPathOS(string) string {
	return "unknown"
}
