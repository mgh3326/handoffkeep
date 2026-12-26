/** The Korean message for each store failure any console write can answer
 * (api.AnswerError). Each surface's own message table spreads these. */
export const STORE_FAILURE_MESSAGES: Record<string, string> = {
  store_unavailable: "저장소에 연결하지 못했습니다. 잠시 후 다시 시도하세요.",
  store_retryable: "다른 변경과 겹쳐 저장하지 못했습니다. 다시 시도하세요.",
  store_outcome_unknown: "저장되었는지 확인하지 못했습니다. 새로고침해 확인한 뒤 다시 시도하세요.",
};
