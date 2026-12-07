FROM node:22-alpine AS web
WORKDIR /src
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.25-alpine AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/amtcommander ./cmd/amtcommander

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=server /out/amtcommander /amtcommander
COPY --from=server /src/internal/session/licenses /licenses/session
COPY --from=web /src/dist /web
ENV AMTC_WEB_DIR=/web
EXPOSE 8080 9090
ENTRYPOINT ["/amtcommander"]
