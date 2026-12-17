# Builds the throwaway spike gateway for the pre-gate. Build context: repo root.
FROM golang:1.27 AS build
WORKDIR /src
COPY docs/superpowers/spikes/2026-12-09-failover/gw/ ./
RUN CGO_ENABLED=0 go build -o /gw .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /gw /gw
ENTRYPOINT ["/gw"]
