# Research notes (2026-12-07)
- gfxcapture: FFmpeg >= 8.1. `-filter_complex gfxcapture=window_exe='(?i)^VALORANT-Win64-Shipping\.exe$':max_framerate=60:capture_cursor=0,fps=60`
  outputs d3d11 frames (nvenc/amf direct; libx264 needs `hwdownload,format=bgra,format=yuv420p`). EOF when window closes. options: width/height/resize_mode=scale_aspect.
- ddagrab fallback: `ddagrab=output_idx=0:framerate=60` (d3d11 frames), libx264 needs hwdownload,format=bgra.
- ffmpeg zip: https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip -> ffmpeg-master-latest-win64-gpl/bin/ffmpeg.exe (~206MB)
- Riot lockfile: %LOCALAPPDATA%\Riot Games\Riot Client\Config\lockfile  name:pid:port:password:protocol; basic auth riot:password; self-signed TLS.
  GET /chat/v1/session -> puuid; GET /chat/v4/presences -> {presences:[{puuid,product,private(base64 json)}]}
  private JSON: fields flat OR nested in matchPresenceData/partyPresenceData: sessionLoopState(MENUS/PREGAME/INGAME), matchMap(/Game/Maps/Bonsai/Bonsai), queueId, provisioningFlow, partyOwnerMatchScoreAllyTeam/EnemyTeam (seen top-level). Search all levels.
- ffmpeg raw audio over tcp: `-f s16le -ar 48000 -ac 2 -i tcp://127.0.0.1:PORT?listen=1` (ffmpeg must listen before dial; retry).
