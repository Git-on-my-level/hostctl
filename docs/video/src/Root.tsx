import React from "react";
import {Composition} from "remotion";
import {Launch} from "./Launch";
// @ts-ignore plain JS timeline shared with the audio script
import {T, FPS} from "./timeline.js";

export const RemotionRoot: React.FC = () => (
  <>
    <Composition id="Launch" component={Launch} durationInFrames={Math.round(T.total * FPS)} fps={FPS} width={1920} height={1080}
      defaultProps={{audio: true}} />
    <Composition id="LaunchSquare" component={Launch} durationInFrames={Math.round(T.total * FPS)} fps={FPS} width={1080} height={1080}
      defaultProps={{audio: true}} />
  </>
);
