.PHONY: e2e

E2E_FILTER ?=

e2e:
	E2E_FILTER="$(E2E_FILTER)" ./test/e2e/run.sh