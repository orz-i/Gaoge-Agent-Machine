# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md).

## Development

Go 1.25 or newer.

```sh
go test ./...
go build ./cmd/gam
go run ./cmd/gam version
```

Initial target: trusted local workspaces and isolated Linux containers.
Local execution has the privileges of the calling OS user.
