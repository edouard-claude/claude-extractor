APP := claude-extractor
# Allowlist only: never include claude-export/ dumps or local profiles.
SRC := main.go go.mod go.sum Makefile README.md

.PHONY: build zip clean

build:
	go build -o $(APP) .

zip:
	rm -f $(APP).zip
	zip $(APP).zip $(SRC)

clean:
	rm -f $(APP) $(APP).zip
