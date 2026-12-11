import React from "react";
import {AbsoluteFill, Audio, staticFile, useCurrentFrame, useVideoConfig} from "remotion";
// @ts-ignore plain JS so the audio script can share the timeline
import {render} from "./scene.js";

// Every frame is render(t): a pure function of time drawn into a 1280x720 viewBox
// and scaled to the composition size.
export const Launch: React.FC<{audio: boolean}> = ({audio}) => {
  const frame = useCurrentFrame();
  const {fps} = useVideoConfig();
  return (
    <AbsoluteFill style={{backgroundColor: "#0d1117"}}>
      <svg viewBox="0 0 1280 720" preserveAspectRatio="xMidYMid meet" style={{width: "100%", height: "100%"}}
        dangerouslySetInnerHTML={{__html: render(frame / fps)}} />
      {audio ? <Audio src={staticFile("launch-audio.wav")} /> : null}
    </AbsoluteFill>
  );
};
