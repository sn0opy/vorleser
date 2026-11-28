export GOFLAGS := -tags=embedded

FFMPEG_LIB := third_party/ffmpeg-statigo/lib/embedded/$(shell go env GOOS)_$(shell go env GOARCH)/libffmpeg.a

.PHONY: fmt lint test build

fmt: $(FFMPEG_LIB)
	go fix ./...
	golangci-lint fmt ./...

lint: $(FFMPEG_LIB)
	golangci-lint run ./...

test: $(FFMPEG_LIB)
	go test ./...

build: $(FFMPEG_LIB)
	go build -o vorleser ./cmd/vorleser

$(FFMPEG_LIB):
	git submodule update --init
	cd third_party/ffmpeg-statigo && go run ./cmd/download-lib
