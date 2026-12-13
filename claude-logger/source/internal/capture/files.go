// Package capture names the files of a capture directory, which the proxy
// writes and the UI reads.
package capture

const (
	// RequestFile is the request body, byte for byte.
	RequestFile = "request.json"
	// RawResponseFile is the response body, byte for byte.
	RawResponseFile = "response.raw"
	// ReadableResponseFile is the readable form of RawResponseFile, written
	// only when that is a binary event-stream or gzipped.
	ReadableResponseFile = "response.decoded"
	// FormattedFile is the structured document built from the capture.
	FormattedFile = "formatted.json"
)
