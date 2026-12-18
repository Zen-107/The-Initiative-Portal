# Stage 1: build both programs
FROM golang:1.25.7-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o main ./cmd/server \
 && CGO_ENABLED=0 GOOS=linux go build -o migrate ./cmd/migrate

# Stage 2: run
FROM alpine:3.22
RUN apk --no-cache add ca-certificates
WORKDIR /app
COPY --from=builder /app/main /app/migrate ./
COPY --from=builder /app/web ./web
EXPOSE 8080
CMD ["./main"]
