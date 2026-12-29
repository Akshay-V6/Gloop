//go:build !windows

package proc

import "errors"

func New() (System, error) {
	return nil, errors.New("only Windows is supported; try --demo to look around")
}
