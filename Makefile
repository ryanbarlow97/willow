# The default target of this Makefile is...
all::

# Willow is built with the go command; this Makefile only gives the usual
# targets their usual names. Define prefix to install somewhere other than
# your home directory:
#
#	make prefix=/usr/local install

prefix = $(HOME)
bindir = $(prefix)/bin

GO = go
INSTALL = install
PROGRAMS = wlw willow willow-docs

all::
	$(GO) build -o bin/ ./cmd/...

# The client for Windows desktops, from any system.
wlw.exe:
	GOOS=windows GOARCH=amd64 $(GO) build -o bin/ ./cmd/wlw

test:
	$(GO) test ./...

# What the check-style workflow runs.
style:
	@unformatted=$$(gofmt -l .); if test -n "$$unformatted"; then \
		echo "gofmt needs to be run on:"; echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...

install: all
	$(INSTALL) -d -m 755 '$(DESTDIR)$(bindir)'
	for p in $(PROGRAMS); do \
		$(INSTALL) -m 755 bin/$$p '$(DESTDIR)$(bindir)' || exit 1; \
	done

# The reference as a static site in site/.
doc: all
	bin/willow-docs build --out site

# Rebuild Documentation/assets from web/ (needs Node.js).
doc-assets:
	cd web && npm ci && npm run build

clean:
	$(GO) clean
	$(RM) -r bin site

.PHONY: all wlw.exe test style install doc doc-assets clean
