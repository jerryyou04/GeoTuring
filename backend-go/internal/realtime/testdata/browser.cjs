// Exercise the same client library and event names used by frontend/src/main.tsx.
const assert = require("node:assert/strict");
const { createRequire } = require("node:module");
const path = require("node:path");
const frontend = createRequire(path.resolve(__dirname, "../../../../frontend/package.json"));
const { io } = frontend("socket.io-client");
const [url, origin, scenario, otherURL = url] = process.argv.slice(2);
const cluster = scenario === "cluster";
const sockets = [];
const location = { lat: 43.66, lng: -79.35, region: "Ontario", country: "Canada" };
const archive = scenario === "archive";

async function adminClient() {
  const base = url + "/admin/test-console/";
  const login = await fetch(otherURL + "/admin/test-console/login", {
    method:"POST", headers:{ Origin:origin, "Content-Type":"application/json" },
    body:JSON.stringify({password:"fixture"}),
  });
  assert.equal(login.status, 200);
  const { token } = await login.json();
  return async path => {
    const response = await fetch(base + path, {headers:{Origin:origin, Authorization:"Bearer "+token}});
    assert.equal(response.status, 200);
    return response.json();
  };
}

function wait(socket, name, test = () => true) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      socket.off(name, handler);
      reject(Error("timeout waiting for " + name + " on " + socket.player));
    }, scenario === "provider" ? 10000 : 5500);
    function handler(data) {
      if (!test(data)) return;
      clearTimeout(timer);
      socket.off(name, handler);
      resolve(data);
    }
    socket.on(name, handler);
  });
}
async function connect(player, transports, endpoint = url) {
  const socket = io(endpoint, { transports, tryAllTransports: true, autoConnect: false,
    forceNew: true, reconnection: false, extraHeaders: {Origin:origin} });
  sockets.push(socket);
  socket.player = player;
  socket.received = [];
  socket.onAny((name, data) => socket.received.push({ name, data }));
  const ready = wait(socket, "connected");
  socket.connect();
  assert.equal((await ready).socketId, socket.id);
  assert.equal(socket.io.engine.transport.name, transports[0]);
  const clock = await socket.timeout(2000).emitWithAck("clock:sync", {});
  assert.ok(Math.abs(Date.now() - clock.serverNow) < 2000);
  return socket;
}
async function send(socket, sessionId, id, text, requestId = id) {
  return socket.timeout(3000).emitWithAck("chat:message", {
    sessionId, text, clientMessageId: id, requestId,
    playerId: "ignored-field",
  });
}
async function run() {
  const admin = (archive || cluster) && await adminClient();
  const a = await connect("player-A", ["websocket", "polling"]);
  const b = await connect("player-B", ["polling"], otherURL);
  const missing = wait(a, "session:resume_failed");
  a.emit("session:resume", {playerId:a.player});
  assert.equal((await missing).reason, "not_found");

  const invalid = wait(a, "queue:error");
  a.emit("queue:join", {playerId:a.player, location:{lat:null,lng:42}});
  assert.equal((await invalid).code, "location_required");
  const created = Promise.all([wait(a,"session:created"), wait(b,"session:created")]);
  const start = Promise.all([wait(a,"turn:update"),wait(b,"turn:update")]);
  const searching = wait(a,"queue:status", state => state.status === "searching");
  a.emit("queue:join", {playerId:a.player, location});
  await searching;
  if (admin) {
    const { waiting, rooms } = await admin("rooms");
    assert.equal(rooms.length, 0);
    assert.equal(waiting.length, 1);
    assert.equal(waiting[0].socketId, a.id);
    assert.equal(waiting[0].location.lat, 43.7);
    assert.equal(waiting[0].connected, true);
  }
  b.emit("queue:join", {playerId:b.player, location});
  const [x, y] = await created;
  const sessionId = x.sessionId;
  assert.match(sessionId, /^[a-z0-9]{4,40}$/i);
  assert.equal(y.sessionId, sessionId);
  assert.equal(x.chatEndsAt-x.chatStartsAt,135000);
  assert.equal(x.chatSeconds,135);
  const [ta, tb] = await start;
  assert.notEqual(ta.currentTurn, tb.currentTurn);
  assert.equal(ta.turnEndsAt,tb.turnEndsAt);
  assert.equal(ta.required,2);
  const [first, second] = ta.currentTurn === "player" ? [a,b] : [b,a];
  const premature = wait(first,"guess:error");
  first.emit("round:lock",{sessionId});
  assert.equal((await premature).code, "not_ready");
  const bad = wait(second,"chat:error");
  const rejected = await send(second,sessionId,"no","wrong seat");
  assert.equal(rejected.ok,false);
  assert.equal(rejected.code,"not_your_turn");
  assert.equal((await bad).requestId,"no");
  let original;
  for (let i=0; i<4; ++i) {
    const [author,other] = i%2 ? [second,first] : [first,second];
    const incoming = wait(other,"partner:message");
    const advanced = wait(other,"turn:update", t => t.currentTurn === "player");
    const response = await send(author,sessionId,"client"+i,"  hi "+i+"  ");
    assert.equal(response.ok,true);
    assert.equal(response.requestId,"client"+i);
    assert.equal(response.message.clientMessageId,"client"+i);
    assert.equal(response.message.author,"player");
    assert.equal(response.message.text,"hi "+i);
    const partner = (await incoming).message;
    assert.equal(partner.id,response.message.id);
    assert.equal(partner.author,"partner");
    assert.ok(!("clientMessageId" in partner));
    const counts = (await advanced).counts;
    assert.equal(counts.player+counts.partner,i+1);
    if (!i) original=response.message;
  }

  const intruder = await connect("player-C",["websocket"]);
  const denied = wait(intruder,"session:resume_failed");
  intruder.emit("session:resume",{sessionId,playerId:intruder.player});
  assert.equal((await denied).reason,"not_found");
  assert.equal((await send(intruder,sessionId,"fake","hello")).ok,false);

  const replacement = await connect(first.player,["websocket"]);
  const removed = wait(first,"session:superseded");
  const resumed = wait(replacement,"session:resumed");
  replacement.emit("session:resume",{playerId:first.player});
  assert.equal((await removed).sessionId,sessionId);
  const snapshot = await resumed;
  assert.equal(snapshot.messages.length,4);
  assert.deepEqual(snapshot.messages[0],original);
  assert.equal(snapshot.messages[1].clientMessageId,undefined);
  assert.equal(snapshot.turnState.currentTurn,"player");
  const reclaim = wait(first,"session:resume_failed");
  first.emit("session:resume",{sessionId,playerId:first.player});
  assert.equal((await reclaim).reason,"superseded");
  assert.equal((await send(first,sessionId,"stale","late")).ok,false);
  const locks = Promise.all([wait(replacement,"round:locked"),wait(second,"round:locked")]);
  second.emit("round:lock",{sessionId});
  const [lock1,lock2] = await locks;
  assert.equal(lock1.guessEndsAt,lock2.guessEndsAt);
  assert.match(lock2.message,/^You locked/);
  const retry = await send(replacement,sessionId,"client0","different","after-lock");
  assert.equal(retry.requestId,"after-lock");
  assert.deepEqual(retry.message,original);
  assert.equal(second.received.filter(e => e.name==="partner:message").length,2);
  const result = wait(replacement,"session:result");
  replacement.emit("guess:submit",{sessionId,identityGuess:"Human",locationGuess:{lat:43.7,lng:-79.3}});
  const early = await result;
  assert.equal(early.opponentPending,true);
  assert.equal(early.opponentGuess,null);
  assert.equal(early.score.round.earned,1);
  assert.equal(early.distanceKm,0);
  assert.equal(early.actual.lat,43.7);
  assert.equal(early.actual.lng,-79.3);
  assert.equal(early.actual.participantType,"Human");
  assert.equal(early.guess.locationPlaceStatus,archive ? "pending" : "unavailable");
  assert.ok(!second.received.some(e=>e.name==="session:result"));

  replacement.disconnect();
  const final = await connect(first.player,["polling"]);
  const rejoined = wait(final,"session:resumed");
  const replay = wait(final,"session:result");
  final.emit("session:resume",{sessionId,playerId:first.player});
  const restored = await rejoined;
  assert.equal(restored.submitted,true);
  assert.equal(restored.chatLocked,true);
  assert.equal(restored.finalGuessEndsAt,lock1.guessEndsAt);
  assert.deepEqual(await replay,early);
  if (admin) {
    const { waiting, rooms } = await admin("rooms");
    assert.equal(waiting.length, 0);
    assert.equal(rooms.length, 1);
    const room = rooms[0];
    assert.equal(room.id, sessionId);
    assert.equal(room.mode, "human");
    assert.equal(room.aiResponseStatus, null);
    assert.deepEqual(room.messages.map(m => m.text), ["hi 0","hi 1","hi 2","hi 3"]);
    assert.ok(room.participants.find(p => p.socketId === final.id && p.submitted && !p.disconnected));
    assert.ok(room.participants.find(p => p.socketId === second.id && !p.submitted));
    assert.doesNotMatch(JSON.stringify(room), /player-[AB]|clientMessageId|locationGuess/);
  }
  if (archive) {
    const update = wait(final, "guess:place");
    await fetch(url+"/release", {method:"POST"});
    assert.deepEqual(await update, { sessionId, target:"self", status:"resolved",
      place:{label:"Toronto, Ontario, Canada",city:"Toronto",region:"Ontario",country:"Canada",countryCode:"CA"} });
    assert.ok(!second.received.some(e => e.name === "guess:place"));
  }
  const fill = wait(final,"opponent:guess");
  const last = wait(second,"session:result");
  second.emit("guess:submit",{sessionId,identityGuess:"AI",modelFamilyGuess:"Claude"});
  const complete = await last;
  assert.equal(complete.correctIdentity,false);
  assert.equal(complete.opponentPending,false);
  assert.equal(complete.opponentGuess.identityGuess,"Human");
  if (archive) assert.equal(complete.opponentGuess.locationPlace.label, "Toronto, Ontario, Canada");
  assert.equal((await fill).opponentGuess.modelFamilyGuess,"Claude");
  const recovery = await connect(second.player,["websocket"]);
  const retained = wait(recovery,"session:result");
  recovery.emit("session:resume",{sessionId,playerId:second.player});
  assert.deepEqual(await retained,complete);
  if (cluster) {
    assert.equal((await admin("rooms")).instances, 2);
    // Reverse the order of arrival so the other replica owns the rematch.
    const retry = await connect(first.player,["websocket"],otherURL);
    const queued = wait(retry, "queue:status", s => s.status === "searching");
    retry.emit("queue:join",{playerId:first.player, location});
    await queued;
    const pair = Promise.all([wait(retry,"session:created"),wait(recovery,"session:created")]);
    recovery.emit("queue:join",{playerId:second.player, location});
    const [one,two] = await pair;
    assert.equal(one.sessionId,two.sessionId);
    assert.notEqual(one.sessionId,sessionId);
    const snapshot = await admin("rooms");
    assert.deepEqual(snapshot.rooms.map(r=>r.id).sort(),[sessionId,one.sessionId].sort());
    assert.equal(snapshot.waiting.length,0);
    console.log("Cross-server play, reconnect, retained results, rematch and shared admin view passed");
  }
  if (archive) {
    let result;
    for (let i=0; i<100; ++i) {
      result = await admin("history?playerId=PLAYER-b&pageSize=200");
      if (result.total) break;
      await new Promise(resolve => setTimeout(resolve, 20));
    }
    assert.equal(result.total, 1);
    assert.equal(result.pageSize, 100);
    assert.equal(result.games[0].playerId, "player-B");
    assert.equal(result.games[0].transcript.length, 4);
    const page = await admin("history?page=2&pageSize=1");
    assert.ok(page.total >= 2);
    assert.equal(page.games.length, 1);
    assert.equal(page.games[0].sessionId, sessionId);
    assert.equal((await admin("history?playerId=player_")).total, 0);
  }
  console.log("Socket.IO round passed with WebSocket, polling, retry, supersession, private reveal and completed recovery");
}
async function fallback() {
  const old = await connect("player-Q", ["websocket"]);
  const search = wait(old, "queue:status", s => s.status === "searching");
  old.emit("queue:join", {playerId:old.player, location});
  const original = await search;
  old.disconnect();

  const c = await connect(old.player, ["polling"], otherURL);
  const resumed = wait(c, "queue:status", s => s.status === "searching");
  const found = wait(c, "queue:status", s => s.status === "found");
  const created = wait(c, "session:created");
  const firstTurn = wait(c, "turn:update", t => t.currentTurn === "player");
  c.emit("queue:join", {playerId:c.player});
  assert.equal((await resumed).queuedAt, original.queuedAt);
  const match = await found;
  assert.equal(match.queuedAt, original.queuedAt);
  assert.ok(match.serverNow >= original.queuedAt + 2000);
  const { sessionId } = await created;
  await firstTurn;
  for (let i = 1; i <= 2; i++) {
    const next = wait(c, "turn:update", t => t.currentTurn === "player" && t.counts.player === i);
    const reply = wait(c, "partner:message");
    assert.equal((await send(c, sessionId, "chat"+i, "Hello "+i)).ok, true);
    assert.equal((await reply).message.text, "Hello there");
    await next;
  }
  await finishAI(c, sessionId);
  console.log("Socket.IO queue recovery, timed AI fallback, scripted chat and final guesses passed");
}

async function provider() {
  const c = await connect("player-provider", ["websocket"]);
  const created = wait(c, "session:created");
  const firstTurn = wait(c, "turn:update", t => t.currentTurn === "player");
  c.emit("queue:test_ai", {playerId:c.player, location, modelFamily:"Claude"});
  const { sessionId } = await created;
  await firstTurn;
  for (let i = 1; i <= 2; i++) {
    const ready = wait(c, "turn:update", t => t.counts.player === i &&
      (t.currentTurn === "player" || (t.counts.player >= 2 && t.counts.partner >= 2)));
    const ack = await send(c, sessionId, "private-id-"+i, "Hello "+i);
    assert.equal(ack.ok, true);
    await ready;
  }
  const replies = c.received.filter(e => e.name === "partner:message");
  assert.equal(replies.length, 2);
  assert.ok(replies.every(e => e.data.message.text === "hi"));
  const admin = await adminClient();
  const room = (await admin("rooms")).rooms.find(r => r.id === sessionId);
  assert.equal(room.mode, "ai");
  assert.equal(room.participants[1].modelFamily, "Claude");
  assert.ok(["generating","typing","sent"].includes(room.aiResponseStatus.state));
  const sent = room.messages.filter(m => m.authorLabel === "AI");
  assert.equal(sent.length, 2);
  assert.ok(sent.every(m => m.ai.source === "openrouter" && m.ai.targetTypingMs > 0 && m.ai.model));
  assert.doesNotMatch(JSON.stringify(room), /private-id-|player-provider/);
  const result = await finishAI(c, sessionId);
  assert.equal(result.actual.modelFamily, "Claude");
  assert.equal(result.score.round.earned, 1);
  console.log("Socket.IO requested Claude, exchanged two messages each and received both guesses");

  const broken = await connect("player-outage", ["polling"]);
  const round = wait(broken, "session:created");
  const turn = wait(broken, "turn:update");
  const ended = wait(broken, "session:ended");
  broken.emit("queue:test_ai", {playerId:broken.player, location, modelFamily:"Gemini"});
  const game = await round;
  if ((await turn).currentTurn === "player") {
    assert.ok((await send(broken, game.sessionId, "outage", "Hello")).ok);
  }
  assert.match((await ended).message, /not scored/);
  assert.ok(!broken.received.some(e => ["partner:message","session:result"].includes(e.name)));
  console.log("Provider error ended the round without a substitute message or score");
}

async function finishAI(c, sessionId) {
  assert.ok(!c.received.some(({data}) => data.modelFamily || data.participantType));
  const locked = wait(c, "round:locked");
  c.emit("round:lock", {sessionId});
  await locked;
  const reveal = wait(c, "session:result");
  c.emit("guess:submit", {sessionId, identityGuess:"AI", modelFamilyGuess:"Claude"});
  const result = await reveal;
  assert.equal(result.correctIdentity, true);
  assert.equal(result.actual.participantType, "AI");
  assert.ok(["ChatGPT", "Claude", "Gemini", "Grok"].includes(result.actual.modelFamily));
  assert.equal(result.opponentActual.lat, 43.7);
  const opponent = result.opponentPending
    ? c.received.find(e => e.name === "opponent:guess")?.data ?? await wait(c, "opponent:guess")
    : result;
  assert.equal(opponent.opponentGuess.identityGuess, "Human");
  assert.equal(opponent.opponentExplanation, "Local details");
  return result;
}
async function afterCrash() {
  const a = await connect("player-A", ["websocket"]);
  const b = await connect("player-B", ["websocket"]);
  for (const c of [a,b]) {
    const missing = wait(c, "session:resume_failed");
    c.emit("session:resume", {playerId:c.player});
    assert.equal((await missing).reason, "not_found");
  }
  const created = Promise.all([wait(a,"session:created"), wait(b,"session:created")]);
  for (const c of [a,b]) c.emit("queue:join", {playerId:c.player,location});
  const [first,second] = await created;
  assert.equal(first.sessionId,second.sessionId);
  console.log("Both players rematched after the previous owner's lease expired");
}
const play = {human:run, fallback, provider, afterCrash}[scenario] ?? run;
play().catch(error => {console.error(error);process.exitCode=1;})
  .finally(() => sockets.forEach(socket=>socket.disconnect()));
