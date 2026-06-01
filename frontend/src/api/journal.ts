import { apiClient } from "./client";
import {
  journalCrashesResponseSchema,
  journalWindowResponseSchema,
  journalSegmentsResponseSchema,
  type JournalCrashesResponse,
  type JournalWindowResponse,
  type JournalSegmentsResponse,
} from "@/schemas";

export async function getJournalCrashes(): Promise<JournalCrashesResponse> {
  const json = await apiClient.get("api/journal/crashes").json();
  return journalCrashesResponseSchema.parse(json);
}

export interface JournalWindowParams {
  around: string; // RFC3339
  minutes?: number;
}

export async function getJournalWindow(
  params: JournalWindowParams
): Promise<JournalWindowResponse> {
  const search = new URLSearchParams({ around: params.around });
  if (params.minutes != null) search.set("minutes", String(params.minutes));
  const json = await apiClient.get(`api/journal/window?${search.toString()}`).json();
  return journalWindowResponseSchema.parse(json);
}

export async function getJournalSegments(): Promise<JournalSegmentsResponse> {
  const json = await apiClient.get("api/journal/segments").json();
  return journalSegmentsResponseSchema.parse(json);
}
