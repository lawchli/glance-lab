# Builds both binaries into one small image. docker-compose.yml runs it twice:
# once as the dashboard, once as the collector.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/glance-lab . \
 && cd collector && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/glance-lab-collector .

# glibc base: the NVIDIA Container Toolkit injects the host's nvidia-smi, which does not run on musl/Alpine.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /out/glance-lab /out/glance-lab-collector /app/
COPY extras /app/extras
USER 1000:1000
EXPOSE 8000/tcp
ENTRYPOINT ["/app/glance-lab", "--config", "/app/config/glance.yml"]
