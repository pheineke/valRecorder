# --- Windows client (cross-compiled, served at /download/ValRecorder.exe) ---
FROM golang:1.23-alpine AS client
WORKDIR /src/client
COPY client/go.mod client/go.sum ./
RUN go mod download
COPY client/ ./
ARG SERVER_URL=http://raspberrypi.local:8742
RUN V=$(date +%Y%m%d-%H%M) && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build \
      -ldflags "-H windowsgui -s -w -X main.defaultServer=${SERVER_URL} -X main.version=$V" \
      -o /out/ValRecorder.exe . && echo "$V" > /out/ValRecorder.exe.version

# --- server ---
FROM golang:1.23-alpine AS server
WORKDIR /src/server
COPY server/ ./
RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o /out/valrecorder .

FROM alpine:3.20
RUN apk add --no-cache ffmpeg tzdata
ENV TZ=Europe/Berlin DATA_DIR=/data CLIENT_EXE=/app/ValRecorder.exe
COPY --from=client /out/ValRecorder.exe /out/ValRecorder.exe.version /app/
COPY --from=server /out/valrecorder /app/valrecorder
VOLUME /data
EXPOSE 8742/tcp 8743/udp
CMD ["/app/valrecorder"]
