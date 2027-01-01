# Release helpers. Usage:
#
#   make publish v0.3.0   # release, then push main, dev and every tag in one atomic push (asks first)
#   make release v0.3.0   # bump internal requires, vet/test every module, commit, ff main, tag every module
#   make push    v0.3.0   # push a version already released locally (asks first)
#   make untag   v0.3.0   # delete the local tags of that version (before they are pushed)
#   make latest           # print the latest release
#   make check            # vet and test every module, examples included
#   make size-check       # stripped size of some examples; fails on forbidden deps
#
# VERSION=v0.3.0 works too. Only publish and push reach the remote, and only
# after you confirm: a pushed version is final, since the Go proxy may keep it.
# YES=1 skips the confirmation (for a release you have already reviewed).

MODULE  := github.com/joaoprofile/gofi-sdk-go
MODULES := gofi base base/bucket/oci base/bucket/s3 base/cloud/aws base/cloud/oci \
           base/secrets/awssm base/secrets/ocivault iam msq msq/provider/kafka \
           msq/provider/nats msq/provider/oci msq/provider/rabbitmq msq/provider/redis \
           msq/provider/sqs netx netx/awssign netx/grpcx obs sqln sqln/rdsauth

BRANCH := main
DEV    := dev
LATEST  = $(shell git tag -l 'gofi/v*' --sort=-v:refname | head -1 | cut -d/ -f2)

# The version may be given as a goal: make publish v0.3.0
GOAL_VERSION := $(filter v%,$(MAKECMDGOALS))
ifneq ($(GOAL_VERSION),)
VERSION := $(GOAL_VERSION)
.PHONY: $(GOAL_VERSION)
$(GOAL_VERSION): ; @:
endif

# Every module lives in a subdirectory, so every tag is <dir>/<version>; the
# repository root has no module and gets no plain v* tag.
TAGS := $(foreach m,$(MODULES),$(m)/$(VERSION))

.DEFAULT_GOAL := check
.PHONY: release publish push untag latest check check-version size-check

check-version:
	@echo "$(VERSION)" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$$' || { echo "use: make <target> vX.Y.Z (latest is $(LATEST))"; exit 1; }

check:
	@export GOWORK=off; for f in $$(git ls-files '*go.mod'); do \
		m=$$(dirname $$f); echo "check $$m"; \
		(cd $$m && go vet ./... && go test ./... >/dev/null) || { echo "$$m failed: cd $$m && GOWORK=off go test ./..."; exit 1; }; \
	done

# The bump is undone when a check fails or is interrupted, so the same command
# can run again.
release: check-version
	@test -z "$$(git status --porcelain)" || { echo "working tree is not clean: commit or stash first"; exit 1; }
	git fetch -q --tags origin
	@for t in $(TAGS); do test -z "$$(git tag -l $$t)" || { echo "$$t already exists, latest is $(LATEST)"; exit 1; }; done
	git checkout -q $(DEV)
	@for b in origin/$(DEV) origin/$(BRANCH) $(BRANCH); do \
		git merge-base --is-ancestor $$b $(DEV) || { echo "$$b has commits not in $(DEV): merge them first"; exit 1; }; \
	done
	@trap 'git checkout -q -- "*go.mod"; echo "release stopped: nothing was committed or tagged"' EXIT; trap 'exit 130' INT TERM; \
	sed -i -E 's#($(MODULE)[^ ]*) v[0-9]+\.[0-9]+\.[0-9]+#\1 $(VERSION)#' $$(git ls-files '*go.mod') && \
	$(MAKE) -s --no-print-directory check || exit 1; \
	trap - EXIT
	@if [ -n "$$(git status --porcelain)" ]; then git commit -qam "chore: release $(VERSION)" && echo "committed chore: release $(VERSION)"; fi
	git branch -f $(BRANCH) $(DEV)
	@for t in $(TAGS); do git tag -a $$t -m $$t || exit 1; done
	@echo "done: $(words $(TAGS)) tags on $$(git rev-parse --short HEAD)"

publish: release
	@$(MAKE) -s --no-print-directory push VERSION=$(VERSION)

# The branches and the tags go in one atomic push: either all land or none
# does, so no module is published without the ones it requires.
push: check-version
	@for t in $(TAGS); do test -n "$$(git tag -l $$t)" || { echo "$$t does not exist: run make release $(VERSION) first"; exit 1; }; done
	@echo "about to push $(BRANCH), $(DEV) and $(words $(TAGS)) tags of $(VERSION) to origin"; \
	if [ "$(YES)" != "1" ]; then \
		printf "publish $(VERSION)? [y/N] "; read answer; \
		case "$$answer" in y|Y|yes|s|S|sim) ;; *) echo "not pushed: $(VERSION) stays local (make push $(VERSION) to send it, make untag $(VERSION) to drop its tags)"; exit 1;; esac; \
	fi; \
	git push --atomic origin $(BRANCH) $(DEV) $(TAGS) || { echo "push failed: nothing was published; fix it and run: make push $(VERSION)"; exit 1; }; \
	echo "published $(VERSION)"

untag: check-version
	git tag -d $(TAGS)

latest:
	@echo $(LATEST)

# Examples measured by size-check, as <dir>:<import prefixes it must not link>.
GRPC_OTEL := google.golang.org/grpc,go.opentelemetry.io/otel/sdk
VALIDATOR := github.com/go-playground/validator
SIZE_CHECK := \
	examples/iam/login:$(GRPC_OTEL) \
	examples/sqln/filter-api:$(GRPC_OTEL) \
	examples/sqln/search:$(GRPC_OTEL),github.com/go-chi/chi \
	examples/sqln/fulltext:$(GRPC_OTEL),github.com/go-chi/chi,github.com/go-sql-driver/mysql \
	examples/msq/kafka/producer:$(GRPC_OTEL),github.com/jackc/pgx,github.com/golang-migrate/migrate,github.com/redis/go-redis,github.com/go-chi/chi,$(VALIDATOR) \
	examples/msq/rabbitmq/producer:$(GRPC_OTEL),$(VALIDATOR)

size-check:
	@out=$$(mktemp -d); status=0; \
	for entry in $(SIZE_CHECK); do \
		dir=$${entry%%:*}; bad=; \
		(cd $$dir && go build -trimpath -tags grpcnotrace -ldflags='-s -w' -o $$out/bin .) || exit 1; \
		deps=$$(cd $$dir && go list -deps .); \
		for prefix in $$(echo $${entry#*:} | tr , ' '); do \
			echo "$$deps" | grep -q "^$$prefix" && bad="$$bad $$prefix"; \
		done; \
		size=$$(du -h $$out/bin | cut -f1); \
		if [ -n "$$bad" ]; then printf '%-30s %6s  FAIL: links%s\n' $$dir $$size "$$bad"; status=1; \
		else printf '%-30s %6s  ok\n' $$dir $$size; fi; \
	done; \
	rm -rf $$out; exit $$status
