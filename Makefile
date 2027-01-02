# agentd: derleme, test ve dağıtım paketleri.
#
#   make build     bin/agentd
#   make test      biçim, vet ve testler (CI ile aynı)
#   make dogrula   make test + kokpitin tarayıcı testleri (TEST.md)
#   make dist      dist/ altında macOS ve Linux paketleri + SHA256SUMS
#   make app       bu Mac için dist/ altında Agatha.app ve zip'i
#   make install-app   ayrıca ~/Applications'a kurar

# 0.1.0+43bd6fd; sürüm VERSION dosyasında artırılır.
VERSION ?= $(shell cat VERSION)+$(shell git describe --always --dirty --exclude '*' 2>/dev/null || echo dev)
LDFLAGS  = -s -w -X main.Version=$(VERSION)
# Windows yok: PTY katmanı Unix'e özgüdür (WSL2'de linux-amd64 çalışır).
TARGETS  = darwin-arm64 darwin-amd64 linux-amd64 linux-arm64
PACKAGES = $(TARGETS:%=dist/agentd-%.tar.gz)

# Paketlere derleyen kişinin kullanıcı adı ve macOS'un gizli dosya bilgileri girmez.
TAR_OWNER = $(if $(findstring bsdtar,$(shell tar --version)),--uid 0 --gid 0 --uname root --gname root,--owner=root:0 --group=root:0)
export COPYFILE_DISABLE = 1

export CGO_ENABLED = 0

.PHONY: build test web-test dogrula dist app install-app clean FORCE

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/agentd ./cmd/agentd

test:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt gerekli"; exit 1; }
	go vet ./...
	CGO_ENABLED=1 go test -race -count=1 ./...

web-test:
	@test -d tests/web/node_modules || { echo "Önce bir kez: npm ci --ignore-scripts --prefix tests/web"; exit 1; }
	cd tests/web && npx --no-install playwright test

# Sayfa testleri önce: kısa sürer, hata varsa hemen görünür.
dogrula: web-test test

dist: $(PACKAGES)
	cd dist && shasum -a 256 $(notdir $(PACKAGES)) > SHA256SUMS

# FORCE: kaynak değişmiş olabilir, go kendi önbelleğine bakar.
dist/agentd-%.tar.gz: FORCE
	@mkdir -p dist/$*
	GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) go build -trimpath -ldflags '$(LDFLAGS)' -o dist/$*/agentd ./cmd/agentd
	cp LICENSE README.md dist/$*/
	tar $(TAR_OWNER) --no-xattrs -czf $@ -C dist/$* agentd LICENSE README.md
	@rm -r dist/$*

app install-app:
	AGENTD_BUILD_VERSION='$(VERSION)' packaging/macos/build-app.sh $(if $(filter install-app,$@),--install)

clean:
	rm -rf dist bin/agentd
