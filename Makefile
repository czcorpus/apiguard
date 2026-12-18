VERSION=`git describe --tags --always`
BUILD=`date +%FT%T%z`
HASH=`git rev-parse --short HEAD`


LDFLAGS=-ldflags "-w -s -X main.version=${VERSION} -X main.buildDate=${BUILD} -X main.gitCommit=${HASH} -X main.defaultConfigPath=${DEFAULT_CONFIG_PATH}"

all: test build

build:
	go build -o apiguard ${LDFLAGS}

install:
	go install -o apiguard ${LDFLAGS}

clean:
	rm klogproc

test:
	go test ./...

rtest:
	go test -race ./...

# end-to-end tests: a real APIGuard binary against a fake backend
# (see testkit/README.md); e.g. make e2e RUN=MQuery, make e2e V=1
# (only failed tests are printed by default, V=1 prints all of them)
e2e:
	go build -o /tmp/apiguard-e2ereport ./cmd/e2ereport
	go test -tags e2e -count=1 -json ./e2e/... $(if $(RUN),-run '$(RUN)') | /tmp/apiguard-e2ereport $(if $(V),-v)

fakebackend:
	go build -o fakebackend ./cmd/fakebackend

.PHONY: clean install test rtest e2e fakebackend
