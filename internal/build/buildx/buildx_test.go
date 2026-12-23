// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package buildx

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// cannedRunner records one invocation and returns a canned result.
type cannedRunner struct {
	have bool
	err  error
	name string
	args []string
	env  []string
}

func (r *cannedRunner) Run(_ context.Context, name string, args, env []string) ([]byte, error) {
	r.name, r.args, r.env = name, args, env
	return nil, r.err
}

func (r *cannedRunner) Look(string) bool { return r.have }

func TestArgs(t *testing.T) {
	tests := []struct {
		name string
		r    Request
		want string
	}{
		{
			name: "minimal",
			r: Request{Dockerfile: "Dockerfile", Context: ".", Platforms: []string{"linux/amd64"},
				Output: "/tmp/oci"},
			want: "buildx build --file Dockerfile --platform linux/amd64 " +
				"--output type=oci,dest=/tmp/oci,tar=false .",
		},
		{
			name: "everything, args sorted",
			r: Request{
				Dockerfile: "build/Dockerfile.controller", Context: "src",
				Platforms: []string{"linux/amd64", "linux/arm64/v8"}, Target: "runtime",
				Args:   map[string]string{"GO_VERSION": "1.27", "CGO_ENABLED": "0"},
				Output: "/tmp/oci", SourceDateEpoch: "1700000000",
			},
			want: "buildx build --file build/Dockerfile.controller --platform linux/amd64,linux/arm64/v8 " +
				"--target runtime --build-arg CGO_ENABLED=0 --build-arg GO_VERSION=1.27 " +
				"--output type=oci,dest=/tmp/oci,tar=false,rewrite-timestamp=true src",
		},
		{
			name: "secrets sorted by id, between build args and output",
			r: Request{
				Dockerfile: "Dockerfile", Context: ".", Platforms: []string{"linux/amd64"},
				Args: map[string]string{"A": "1"},
				Secrets: []Secret{
					{ID: "npmrc", Src: "/run/secrets/.npmrc"},
					{ID: "gh_token", Env: "GH_TOKEN"},
				},
				Output: "/tmp/oci",
			},
			want: "buildx build --file Dockerfile --platform linux/amd64 --build-arg A=1 " +
				"--secret id=gh_token,env=GH_TOKEN --secret id=npmrc,src=/run/secrets/.npmrc " +
				"--output type=oci,dest=/tmp/oci,tar=false .",
		},
		{
			name: "cache specs in the order given, after secrets and before output",
			r: Request{
				Dockerfile: "Dockerfile", Context: ".", Platforms: []string{"linux/amd64"},
				Secrets:   []Secret{{ID: "tok", Env: "TOK"}},
				CacheFrom: []string{"type=registry,ref=r/c:main", "type=gha,scope=controller"},
				CacheTo:   []string{"type=gha,scope=controller,mode=max"},
				Output:    "/tmp/oci",
			},
			want: "buildx build --file Dockerfile --platform linux/amd64 --secret id=tok,env=TOK " +
				"--cache-from type=registry,ref=r/c:main --cache-from type=gha,scope=controller " +
				"--cache-to type=gha,scope=controller,mode=max " +
				"--output type=oci,dest=/tmp/oci,tar=false .",
		},
	}
	for _, tt := range tests {
		if got := strings.Join(Args(tt.r), " "); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.want)
		}
	}
}

// TestArgsCacheSpecsStayWhole: a spec's commas are buildx's CSV, so each
// spec is one argv element, never split.
func TestArgsCacheSpecsStayWhole(t *testing.T) {
	spec := "type=registry,ref=r.example/cache:x,mode=max"
	args := Args(Request{Dockerfile: "D", Context: ".", Platforms: []string{"linux/amd64"}, Output: "/o",
		CacheFrom: []string{spec}, CacheTo: []string{spec}})
	var got []string
	for i, a := range args {
		if a == "--cache-from" || a == "--cache-to" {
			got = append(got, args[i+1])
		}
	}
	if len(got) != 2 || got[0] != spec || got[1] != spec {
		t.Errorf("cache values = %q, want %q twice", got, spec)
	}
}

func TestBuild(t *testing.T) {
	r := Request{Dockerfile: "Dockerfile", Context: ".", Platforms: []string{"linux/amd64"},
		Output: "/tmp/oci", SourceDateEpoch: "1700000000"}

	runner := &cannedRunner{have: true}
	if err := (Builder{Runner: runner}).Build(context.Background(), r); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if runner.name != "docker" || runner.args[0] != "buildx" ||
		strings.Join(runner.env, " ") != "SOURCE_DATE_EPOCH=1700000000" {
		t.Errorf("ran %s %v env %v", runner.name, runner.args, runner.env)
	}

	tests := []struct {
		name    string
		runner  *cannedRunner
		wantErr string
	}{
		{"no docker", &cannedRunner{have: false}, "docker is not on PATH"},
		{
			"no buildx",
			&cannedRunner{have: true, err: errors.New("docker: exit status 1 (docker: 'buildx' is not a docker command.)")},
			"buildx is not installed",
		},
		{
			"docker driver",
			&cannedRunner{have: true, err: errors.New("docker: exit status 1 (ERROR: Multi-platform build is " +
				"not supported for the docker driver.)")},
			"docker-container",
		},
		{
			"docker driver cache export",
			&cannedRunner{have: true, err: errors.New("docker: exit status 1 (ERROR: failed to build: Cache " +
				"export is not supported for the docker driver. ERROR: cache export feature is currently not " +
				"supported for docker driver.)")},
			"cannot export a build cache",
		},
		{"dockerfile failure", &cannedRunner{have: true, err: errors.New("exit status 1 (RUN false)")}, "RUN false"},
	}
	for _, tt := range tests {
		err := (Builder{Runner: tt.runner}).Build(context.Background(), r)
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: Build = %v, want %q", tt.name, err, tt.wantErr)
		}
	}
}
