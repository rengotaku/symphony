import { useQuery } from "@tanstack/react-query";
import { aggregateGitHubApiCalls, type GitHubApiCallsAggregateParams } from "@/api";

export function useGitHubApiCallsAggregate(params: GitHubApiCallsAggregateParams) {
  return useQuery({
    queryKey: ["github-api-calls", "aggregate", params],
    queryFn: () => aggregateGitHubApiCalls(params),
    placeholderData: (previous) => previous,
  });
}
