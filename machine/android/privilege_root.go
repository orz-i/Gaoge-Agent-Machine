package android

import (
	"bytes"
	"context"
	"errors"
	"strings"
)

type RootAccess struct {
	ViaADBD bool
	SUArgs  []string
}

func (b *Backend) ProbeRoot(ctx context.Context, serial string) (RootAccess, error) {
	if err := validateSerial(serial); err != nil {
		return RootAccess{}, err
	}
	if !b.opts.AllowRoot {
		return RootAccess{}, errors.New("android root access is unavailable")
	}
	checks := []struct {
		args   []string
		suArgs []string
	}{
		{args: []string{"-s", serial, "shell", "id", "-u"}},
		{args: []string{"-s", serial, "shell", "su", "0", "id", "-u"}, suArgs: []string{"su", "0"}},
		{args: []string{"-s", serial, "shell", "su -c 'id -u'"}, suArgs: []string{"su", "-c"}},
	}
	for index, check := range checks {
		var stdout, stderr bytes.Buffer
		code, err := b.runner.Run(ctx, check.args, nil, &stdout, &stderr)
		if err == nil && code == 0 && strings.TrimSpace(stdout.String()) == "0" {
			if index == 0 {
				return RootAccess{ViaADBD: true}, nil
			}
			return RootAccess{SUArgs: check.suArgs}, nil
		}
	}
	return RootAccess{}, errors.New("android root access is unavailable")
}
