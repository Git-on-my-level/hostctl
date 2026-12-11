import {Config} from "@remotion/cli/config";
Config.setVideoImageFormat("png");
Config.setCodec("h264");
Config.setCrf(16);
Config.setPixelFormat("yuv420p");
if (process.env.CHROME) Config.setBrowserExecutable(process.env.CHROME);
