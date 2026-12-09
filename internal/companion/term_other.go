//go:build !darwin && !linux

package companion

type termState struct{}

func makeRaw(fd int) (*termState, error) {
	return &termState{}, nil
}

func restoreTerm(fd int, state *termState) error {
	return nil
}

func getTermSize(fd int) (cols, rows int) {
	return 100, 28
}
