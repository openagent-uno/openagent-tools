import spec from './src/openagent_message_reactions/tool.json' with {type: 'json'};
export const reactionTool = spec;
export const emojis = spec.inputSchema.properties.emoji.enum.filter(Boolean);

export async function messageReactions(args, { recent, save }) {
  if (!args || typeof args !== 'object' || Array.isArray(args)) throw new TypeError('Expected an object');
  const write = Object.keys(args).length !== 0;
  if (write && (Object.keys(args).sort().join(',') !== 'emoji,message_id' ||
    typeof args.message_id !== 'string' || !args.message_id || args.message_id.length > 256 ||
    (args.emoji !== '' && !emojis.includes(args.emoji)))) throw new TypeError('Invalid reaction');
  const messages = (await recent()).slice(0,64).filter(row => ['user','assistant'].includes(row.role))
    .map(({id,role,text,reactions}) => ({message_id:id,role,preview:(text ?? '').slice(0,160),reactions:reactions ?? {}}));
  if (!write) return {messages};
  if (!messages.some(row => row.message_id === args.message_id)) throw new Error('Message is not in this conversation');
  const emoji = args.emoji || null;
  await save(args.message_id, emoji);
  return {message_id:args.message_id, emoji};
}
