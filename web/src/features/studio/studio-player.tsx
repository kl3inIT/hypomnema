import { MediaFullscreenButton } from "media-chrome/react"

import {
  VideoPlayer,
  VideoPlayerContent,
  VideoPlayerControlBar,
  VideoPlayerMuteButton,
  VideoPlayerPlayButton,
  VideoPlayerSeekBackwardButton,
  VideoPlayerSeekForwardButton,
  VideoPlayerTimeDisplay,
  VideoPlayerTimeRange,
  VideoPlayerVolumeRange,
} from "@/components/kibo-ui/video-player"

// StudioPlayer is the Studio's player (issue #2531): Kibo UI's video player (`shadcn add @kibo-ui/video-player`, on
// Mux's media-chrome), composed as Kibo's own example is, with media-chrome's fullscreen button, which the native
// controls had. The video element is still the browser's, so it reads the MP4 with ranges as it did, and the poster
// shows until it plays; media-chrome's controller takes the keyboard (space or k plays, arrows seek, m mutes, f goes
// fullscreen). The MP4's download stays in the page's bar. A bar narrower than a container's `sm` width (a phone, or a narrow workbench pane) keeps play, the time, mute and fullscreen;
// its volume is the phone's buttons.
export function StudioPlayer({
  src,
  poster,
  label,
  testId,
}: {
  src: string
  poster?: string
  label: string
  testId: string
}) {
  return (
    <VideoPlayer className="@container size-full overflow-hidden rounded-lg bg-black shadow-lg">
      {/* oxlint-disable-next-line jsx-a11y/media-has-caption -- the captions are burned into the picture, or none */}
      <VideoPlayerContent
        slot="media"
        src={src}
        poster={poster}
        aria-label={label}
        data-testid={testId}
        playsInline
        preload="metadata"
        className="size-full object-contain"
      />
      <VideoPlayerControlBar>
        <VideoPlayerPlayButton />
        <VideoPlayerSeekBackwardButton seekOffset={5} className="@max-sm:hidden" />
        <VideoPlayerSeekForwardButton seekOffset={5} className="@max-sm:hidden" />
        <VideoPlayerTimeRange className="min-w-0 flex-1" />
        <VideoPlayerTimeDisplay showDuration />
        <VideoPlayerMuteButton />
        <VideoPlayerVolumeRange className="@max-sm:hidden" />
        <MediaFullscreenButton className="p-2.5" />
      </VideoPlayerControlBar>
    </VideoPlayer>
  )
}
