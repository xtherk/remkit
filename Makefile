.PHONY: build build-all sync-skill test clean

DIST := dist

sync-skill:
	@mkdir -p skills/remkit/references
	@cp docs/AI-CLI-GUIDE.md skills/remkit/references/cli.md
	@cp docs/AI-MCP-GUIDE.md skills/remkit/references/mcp.md
	@cp docs/AI-CUA-GUIDE.md skills/remkit/references/cua.md
	@cp docs/AI-SETUP-GUIDE.md skills/remkit/references/setup.md

build: sync-skill
	@mkdir -p $(DIST)/docs $(DIST)/skills
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(DIST)/remkit ./cmd/remkit
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(DIST)/remkit-agent ./cmd/remkit-agent
	cp docs/AI-CLI-GUIDE.md docs/AI-MCP-GUIDE.md docs/AI-CUA-GUIDE.md docs/AI-SETUP-GUIDE.md $(DIST)/docs/
	rm -rf $(DIST)/skills/remkit && cp -r skills/remkit $(DIST)/skills/remkit
	rm -rf $(DIST)/browser_extension && cp -r browser_extension $(DIST)/browser_extension

build-all: sync-skill
	@for target in windows/amd64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do \
		GOOS=$${target%/*}; GOARCH=$${target#*/}; \
		EXT=""; [ "$$GOOS" = "windows" ] && EXT=".exe"; \
		OUT="$(DIST)/$$GOOS-$$GOARCH"; \
		mkdir -p "$$OUT/docs" "$$OUT/skills"; \
		echo "Building $$GOOS/$$GOARCH..."; \
		GOOS=$$GOOS GOARCH=$$GOARCH CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$$OUT/remkit$$EXT" ./cmd/remkit; \
		GOOS=$$GOOS GOARCH=$$GOARCH CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$$OUT/remkit-agent$$EXT" ./cmd/remkit-agent; \
		if [ "$$GOOS" = "windows" ] && [ -f bin/bash.exe ]; then cp bin/bash.exe "$$OUT/bash.exe"; fi; \
		rm -f "$$OUT/open-computer-use$$EXT" "$$OUT/ocu$$EXT"; \
		if [ -f "bin/$$GOOS-$$GOARCH/open-computer-use$$EXT" ]; then \
			cp "bin/$$GOOS-$$GOARCH/open-computer-use$$EXT" "$$OUT/open-computer-use$$EXT"; \
		elif [ -f "bin/$$GOOS-$$GOARCH/ocu$$EXT" ]; then \
			cp "bin/$$GOOS-$$GOARCH/ocu$$EXT" "$$OUT/open-computer-use$$EXT"; \
		elif [ -f "bin/open-computer-use-$$GOOS-$$GOARCH$$EXT" ]; then \
			cp "bin/open-computer-use-$$GOOS-$$GOARCH$$EXT" "$$OUT/open-computer-use$$EXT"; \
		elif [ -f "bin/ocu-$$GOOS-$$GOARCH$$EXT" ]; then \
			cp "bin/ocu-$$GOOS-$$GOARCH$$EXT" "$$OUT/open-computer-use$$EXT"; \
		else \
			ARCH=$$(ls -1 bin/open-computer-use*-$$GOOS-$$GOARCH.tar.gz bin/open-computer-use*-$$GOOS-$$GOARCH.tgz bin/open-computer-use*-$$GOOS-$$GOARCH.zip bin/ocu*-$$GOOS-$$GOARCH.tar.gz bin/ocu*-$$GOOS-$$GOARCH.tgz bin/ocu*-$$GOOS-$$GOARCH.zip 2>/dev/null | sort -V | tail -n 1); \
			if [ -n "$$ARCH" ]; then \
				TMPD=$$(mktemp -d); \
				case "$$ARCH" in *.zip) unzip -q "$$ARCH" -d "$$TMPD" ;; *) tar -xzf "$$ARCH" -C "$$TMPD" ;; esac; \
				FOUND=$$(find "$$TMPD" -type f \( -name "open-computer-use$$EXT" -o -name "ocu$$EXT" \) | head -n 1); \
				[ -n "$$FOUND" ] && cp "$$FOUND" "$$OUT/open-computer-use$$EXT"; \
				rm -rf "$$TMPD"; \
			elif [ "$$GOOS" = "windows" ] && [ "$$GOARCH" = "amd64" ] && [ -f bin/open-computer-use.exe ]; then \
				cp bin/open-computer-use.exe "$$OUT/open-computer-use.exe"; \
			elif [ "$$GOOS" = "windows" ] && [ "$$GOARCH" = "amd64" ] && [ -f bin/ocu.exe ]; then \
				cp bin/ocu.exe "$$OUT/open-computer-use.exe"; \
			fi; \
		fi; \
		cp docs/AI-CLI-GUIDE.md docs/AI-MCP-GUIDE.md docs/AI-CUA-GUIDE.md docs/AI-SETUP-GUIDE.md "$$OUT/docs/"; \
		rm -rf "$$OUT/skills/remkit" && cp -r skills/remkit "$$OUT/skills/remkit"; \
		rm -rf "$$OUT/browser_extension" && cp -r browser_extension "$$OUT/browser_extension"; \
	done

test:
	go test -v ./...

clean:
	rm -rf $(DIST)
