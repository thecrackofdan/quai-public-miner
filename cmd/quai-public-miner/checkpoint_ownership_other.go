//go:build !linux

package main

import (
	"errors"
	"os"
)

func ownCheckpointDirectory(string) (*os.File, string, error) {
	return nil, "", errors.New("exclusive checkpoint directory ownership requires Linux")
}
