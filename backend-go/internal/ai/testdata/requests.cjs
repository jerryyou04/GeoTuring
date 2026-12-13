// Exercise the original adapter without loading operator settings or making requests.
for (const key of Object.keys(process.env)) {
  if (key.toUpperCase().startsWith("OPENROUTER_")) delete process.env[key];
}
process.env.OPENROUTER_API_KEY = "test";
process.env.OPENROUTER_CHAT_PROMPT = "chat {{#OPENING}}first{{/OPENING}}{{#REPLY}}next{{/REPLY}}";
process.env.OPENROUTER_GUESS_PROMPT = "judge";
const { createOpenRouterAiProvider } = require("../../../../backend/ai/openRouterProvider");
const { MODEL_FAMILIES } = require("../../../../backend/ai/common");
const requests = [];
global.fetch = async (url, options) => {
  const body = JSON.parse(options.body);
  requests.push(body);
  const content = body.session_id ? "hello" : '{"verdict":"human"}';
  return {ok:true, json:async () => ({choices:[{message:{content}}]})};
};

async function run() {
  for (const family of MODEL_FAMILIES) {
    const p = createOpenRouterAiProvider(family);
    const lines = [{author:"partner", text:"hey"}, {author:"player", text:"howdy"}];
    await p.generateReply([], {sessionId:"key"});
    await p.generateReply(lines, {sessionId:"key"});
    await p.generateGuess(lines);
  }
  process.stdout.write(JSON.stringify(requests));
}
run().catch(e => { console.error(e); process.exitCode = 1; });
