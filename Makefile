.PHONY: build build-all sync-skill test clean

DIST := dist

sync-skill:
	@mkdir -p skills/remkit/references
	@cp docs/AI-CLI-GUIDE.md skills/remkit/references/cli.md
	@cp docs/AI-MCP-GUIDE.md skills/remkit/references/mcp.md

build: sync-skill
	@mkdir -p $(DIST)/docs $(DIST)/skills
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(DIST)/remkit ./cmd/remkit
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(DIST)/remkit-agent ./cmd/remkit-agent
	cp docs/AI-CLI-GUIDE.md docs/AI-MCP-GUIDE.md $(DIST)/docs/
	rm -rf $(DIST)/skills/remkit && cp -r skills/remkit $(DIST)/skills/remkit

build-all: sync-skill
	@for target in windows/amd64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do \
		GOOS=$${target%/*} GOARCH=$${target#*/} CGO_ENABLED=0; \
		EXT=""; [ "$$GOOS" = "windows" ] && EXT=".exe"; \
		OUT="$(DIST)/$$GOOS-$$GOARCH"; \
		mkdir -p "$$OUT/docs" "$$OUT/skills"; \
		echo "Building $$GOOS/$$GOARCH..."; \
		GOOS=$$GOOS GOARCH=$$GOARCH CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$$OUT/remkit$$EXT" ./cmd/remkit; \
		GOOS=$$GOOS GOARCH=$$GOARCH CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$$OUT/remkit-agent$$EXT" ./cmd/remkit-agent; \
		if [ "$$GOOS" = "windows" ] && [ -f bin/bash.exe ]; then cp bin/bash.exe "$$OUT/bash.exe"; fi; \
		cp docs/AI-CLI-GUIDE.md docs/AI-MCP-GUIDE.md "$$OUT/docs/"; \
		rm -rf "$$OUT/skills/remkit" && cp -r skills/remkit "$$OUT/skills/remkit"; \
	done

test:
	go test -v ./...

clean:
	rm -rf $(DIST)
