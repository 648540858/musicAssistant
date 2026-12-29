//go:build !cgo

package transcode

// RepairToFLAC in !cgo builds returns ErrUnsupported.
func RepairToFLAC(src, dst string) error {
	return ErrUnsupported
}
