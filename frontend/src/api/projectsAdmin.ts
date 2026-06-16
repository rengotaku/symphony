import { apiClient } from "./client";

export interface StatusFieldOption {
  id: string;
  name: string;
  color: string;
  description: string;
}

export interface StatusFieldOptionsResponse {
  options: StatusFieldOption[];
}

export interface UpdatedOptionRow {
  name: string;
  before: string;
  after: string;
  changed: boolean;
  skipped: boolean;
}

export interface UpdateDescriptionsResponse {
  changed: number;
  noop: number;
  options: UpdatedOptionRow[];
}

export async function getStatusFieldOptions(): Promise<StatusFieldOptionsResponse> {
  return apiClient
    .get("api/projects/status-field-options")
    .json() as Promise<StatusFieldOptionsResponse>;
}

export async function updateStatusDescriptions(): Promise<UpdateDescriptionsResponse> {
  return apiClient
    .post("api/projects/update-status-descriptions")
    .json() as Promise<UpdateDescriptionsResponse>;
}
