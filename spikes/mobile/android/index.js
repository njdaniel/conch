/**
 * @format
 */

import { AppRegistry } from 'react-native';
import { registerGlobals } from '@livekit/react-native';
import App from './App';
import { name as appName } from './app.json';
import { keepingClose } from './src/app/keptClose';

// LiveKit's globals (WebRTC, URL, streams) before anything uses livekit-client.
registerGlobals();

// A socket closed while it connects stays closed (#3711, keptClose.ts).
globalThis.WebSocket = keepingClose(globalThis.WebSocket);

AppRegistry.registerComponent(appName, () => App);
