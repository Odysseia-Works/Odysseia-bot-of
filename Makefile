.PHONY: build test check scan linux
build:
	CGO_ENABLED=0 go build -trimpath -o odysseia-bot ./cmd/odysseia-bot
test:
	go vet ./... && go test ./...
# 检查示例配置；有 private/config/（自己服务器的真实配置，不建议提交）时一并检查。
check:
	BOT_ALLOW_PLACEHOLDER_IDS=1 BOT_CONFIG=config/config.example.yaml go run ./cmd/odysseia-bot -check
	BOT_ALLOW_PLACEHOLDER_IDS=1 BOT_CONFIG=config/archive.example.yaml go run ./cmd/odysseia-bot -check
	@for f in private/config/config.yaml private/config/archive.main.yaml; do \
		if [ -f $$f ]; then echo "检查 $$f"; BOT_CONFIG=$$f go run ./cmd/odysseia-bot -check || exit 1; fi; \
	done
# 内容检查：仓库里不能有真实 Discord ID、token、私人邮箱等
scan:
	python3 scripts/scan.py
linux:
	mkdir -p dist && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/odysseia-bot ./cmd/odysseia-bot
