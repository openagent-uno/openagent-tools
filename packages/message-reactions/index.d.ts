export const reactionTool: { name: string; description: string; inputSchema: Record<string, unknown> };
export const emojis: readonly string[];
export function messageReactions(args: unknown, store: {
  recent(): Promise<Array<{id:string; role:string; text?:string; reactions?:unknown}>>;
  save(id:string, emoji:string|null): Promise<void>;
}): Promise<Record<string, unknown>>;
