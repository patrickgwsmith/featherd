.PHONY: build test vet run clean deploy-cve deploy-rss

build:
	go build -o featherd .

test:
	go test ./...

vet:
	go vet ./...

# FEATHERD_AUTH has no default here either: make run FEATHERD_AUTH=none
run: build
	./featherd --addr 127.0.0.1:8333 --dir data

clean:
	rm -f featherd

# Deploy an example to the exe.dev server: push main to the server's bare
# repo, then run examples/deploy.sh there for that example.
DEPLOY_HOST = featherd.exe.xyz
DEPLOY_REMOTE = exe

deploy-cve:
	git push $(DEPLOY_REMOTE) main
	ssh $(DEPLOY_HOST) bash -s -- cve < examples/deploy.sh

deploy-rss:
	git push $(DEPLOY_REMOTE) main
	ssh $(DEPLOY_HOST) bash -s -- rss-reader < examples/deploy.sh
