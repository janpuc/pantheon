## Summary

- What changed and why.

## Verification

- [ ] `go vet ./...`
- [ ] `go test -race ./...`
- [ ] `cd web && npm run build` (if frontend changed)
- [ ] `helm lint charts/pantheon` (if Helm chart changed)
- [ ] Docs and examples checked for zero private leaks or secrets
