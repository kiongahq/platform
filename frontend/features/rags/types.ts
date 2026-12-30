export type Settings = {
  chunk_size: number;
  overlap: number;
  top_k: number;
  min_score: number;
  mode: "extractive" | "model";
  temperature: number;
  max_tokens: number;
  system_prompt: string;
  user_prompt: string;
  blocked_terms: string[] | null;
};
export const chunkCount = (count: number, kind = "") => `${count} ${kind}${count === 1 ? "chunk" : "chunks"}`;
export type Base = {id: string; name: string; project_id: string; backend: "local" | "pgvector" | "qdrant"};
export type Source = {
  id: string; name: string; knowledge_base_id: string; revision: number;
  enabled?: boolean; status: string; message?: string; note?: string; chunks: number;
};
export type Config = {project_id: string; name: string; settings: Settings; knowledge_base_ids: string[]; revision?: number};
export type Rag = Config & {
  id: string; status: string; message?: string; chunks: number;
  sources: Source[] | null; revision: number;
};
export type Library = {
  items: Rag[]; defaults: Settings; bases: Base[];
  model_available: boolean; embedding_available: boolean;
};
export type Result = {
  system?: string; user?: string; answer?: string; status: string;
  citations?: {
    source_id: string; source_name: string; knowledge_base_id: string;
    text: string; revision: number; chunk: number; score: number;
    // Set when the answer quotes this passage. Counts Unicode characters.
    quote?: {start: number; end: number};
  }[];
};
