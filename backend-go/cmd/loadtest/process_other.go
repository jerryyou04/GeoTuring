//go:build !windows && !linux

package main

import "errors"

func sample(pid int) (usage, error) {
	return usage{}, errors.New("server CPU and RSS sampling requires Windows or Linux")
}
