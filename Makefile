.PHONY: build test race vet fmt

build:
	go build ./...

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

# Benchmarks (see benchmarks/README.md). Results go to benchmarks/results.
BENCH = go run ./benchmarks/cmd/bench

.PHONY: bench bench-quick bench-scaling bench-scaling-quick bench-charts

bench:
	$(BENCH) -profile full -sim-replica-latency 5ms,20ms -sim-s3-latency 10ms,30ms

bench-quick:
	$(BENCH) -profile quick -sim-replica-latency 5ms -sim-s3-latency 5ms

bench-scaling:
	$(BENCH) -experiment scaling -profile full -scale-sync-latency 5ms

bench-scaling-quick:
	$(BENCH) -experiment scaling -profile quick

# Re-render charts from a result file: make bench-charts RESULT=benchmarks/results/<file>.json
bench-charts:
	$(BENCH) -charts-from $(RESULT)

.PHONY: bench-groupcommit bench-groupcommit-quick bench-clean bench-clean-full bench-validate

bench-groupcommit:
	$(BENCH) -experiment groupcommit -profile full

bench-groupcommit-quick:
	$(BENCH) -experiment groupcommit -profile quick

# Clean run on an idle machine: refuses to start above load 2, waits up to 20 minutes
# with WAIT=1, runs quick matrix, scaling and group commit ablation, validates each result.
bench-clean:
	benchmarks/run_clean.sh $(if $(WAIT),--wait)

bench-clean-full:
	benchmarks/run_clean.sh --full $(if $(WAIT),--wait)

# Validate a result file: make bench-validate RESULT=benchmarks/results/<file>.json
bench-validate:
	$(BENCH) -validate $(RESULT)
