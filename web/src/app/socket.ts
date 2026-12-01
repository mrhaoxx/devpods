// The app's one socket to the console (data/ws/socket.ts).
import { Socket, socketURL } from "../data/ws/socket";

export const appSocket = new Socket({ url: socketURL() });

// The socket is opened as whoever the tab's cookie says, once. When that
// changes in another tab (they signed out there), this tab's socket would
// go on as the viewer it was opened as: every tab is told, and asks anew.
const channel = typeof BroadcastChannel === "undefined" ? null : new BroadcastChannel("devpod-session");
if (channel) channel.onmessage = () => appSocket.reconnect();

/** sessionChanged: the viewer signed out (or in): every tab's socket asks who they are anew. */
export function sessionChanged() {
  channel?.postMessage("changed");
  appSocket.reconnect();
}
