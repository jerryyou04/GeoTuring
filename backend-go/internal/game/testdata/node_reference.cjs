// Offline oracle for TestNodeParity. Use the production rule handlers with
// a virtual clock and inert transports. No npm install, listener or credentials.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { createRequire } = require("node:module");

const filename = path.resolve(__dirname, "../../../../backend/server.js");
const load = createRequire(filename);
delete process.env.ADMIN_URL;
const { sanitizeLocation, sanitizeSubmittedGuess } = load("./sanitizers");
const { scoreHumanGuess, scoreAiGuess } = load("./scoring");
const { getMessageCounts } = load("./sessionHelpers");

function score({ Actual: p, Guess: g }) {
  const guess = sanitizeSubmittedGuess({
    identityGuess: g.Identity,
    locationGuess: g.Pin && { lat: g.Pin.Lat, lng: g.Pin.Lng },
    modelFamilyGuess: g.Model,
  });
  const session = { id: "round" };
  let result;
  if (p.Kind === "Human") {
    const { Lat, Lng, Region, Country } = p.Location;
    const location = sanitizeLocation({ lat: Lat, lng: Lng, region: Region, country: Country });
    session.players = { a: {}, b: { location } };
    result = scoreHumanGuess(session, "a", guess);
  } else {
    session.participant = { kind: "AI", modelFamily: p.Model };
    result = scoreAiGuess(session, guess);
  }
  return {
    Read: result.score.read.earned, Round: result.score.round.earned,
    Type: result.score.round.type, DistanceKM: result.distanceKm,
    Explanation: result.explanation, Submitted: result.guess.submitted,
  };
}

function replay(steps) {
  let now = 0;
  const timers = new Set();
  const app = { use() {}, get() {}, post() {} };
  const express = Object.assign(() => app, { json() {} });
  const mocks = {
    express, cors() {}, dotenv: { config() {} },
    http: { createServer: () => ({ listen() {} }) },
    "socket.io": { Server: class { on() {} to() { return { emit() {} }; } } },
    "./aiRuntime": {}, "./aiAdapters": {}, "./admin": { registerAdminRoutes() {} },
    "./leaderboard": { createLeaderboardHandler() {} }, "./queue": { createQueueService() {} },
    "./db": { isDbEnabled: () => false }, "./redis": {},
    "./geocoding": { resolveGuessPlace: () => ({ status: "unavailable" }) },
    "./utils": { ...load("./utils"), pick: list => list[0] },
  };
  const api = { exports: {} };
  vm.runInNewContext(fs.readFileSync(filename, "utf8") +
    "\nmodule.exports = { createHumanSession, handleChatMessage, handleRoundLock, handleGuessSubmit };", {
    module: api, console, Date: { now: () => now },
    require: name => mocks[name] ?? load(name),
    setTimeout(fn, ms) {
      const timer = { fn, at: now + ms };
      timers.add(timer);
      return timer;
    },
    clearTimeout: timer => timers.delete(timer),
  }, { filename });

  function player(id) {
    const socket = { id, data: {}, join() {}, emit() {}, to() { return this; } };
    return { socket, playerId: id, location: { lat: 0, lng: 0 } };
  }
  const players = { a: player("a"), b: player("b") };
  const game = api.exports.createHumanSession(players.a, players.b);
  return steps.map(({ At, Op, Player, ID }) => {
    for (;;) {
      const next = [...timers].sort((a, b) => a.at - b.at)[0];
      if (!next || next.at > At) break;
      now = next.at;
      timers.delete(next);
      next.fn();
    }
    now = At;
    const socket = players[Player]?.socket;
    const payload = { sessionId: game.id, text: "hi", clientMessageId: ID, identityGuess: "AI" };
    if (Op === "send") api.exports.handleChatMessage(socket, payload, () => {});
    if (Op === "lock") api.exports.handleRoundLock(socket, payload);
    if (Op === "guess") api.exports.handleGuessSubmit(socket, payload);
    const counts = getMessageCounts(game);
    return {
      Phase: game.ended ? "aborted" : game.completed ? "completed" : game.chatLocked
        ? "guessing" : game.turnOwner ? "chatting" : "created",
      Owner: game.ended ? "" : game.turnOwner || "",
      TurnEnds: game.ended ? 0 : game.turnEndsAt || 0,
      ChatStarts: game.chatStartsAt, ChatEnds: game.chatEndsAt, GuessEnds: game.finalGuessEndsAt || 0,
      Counts: [counts.player, counts.partner],
      Resolved: [game.players.a.submitted, game.players.b.submitted],
    };
  });
}

const { Scores, Rounds } = JSON.parse(fs.readFileSync(0, "utf8"));
process.stdout.write(JSON.stringify({ Scores: Scores.map(score), Rounds: Rounds.map(replay) }));
