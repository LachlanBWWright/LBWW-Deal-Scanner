import type { QueryFormState, QueryItem, SearchResultItem } from "../components/queryTypes";

export const sampleQuery: QueryItem = {
  id: "demo-camera", type: "cashConverters", dmOnly: false,
  name: "Mirrorless camera", scanMode: "siteWide", maxPrice: 600,
  requiredPhrases: "camera", requiredMatchMode: "all",
  excludePhrases: "faulty, parts", excludeMatchMode: "any",
  displayUrl: "https://example.com/catalogue/cameras",
};
export const sampleResults: SearchResultItem[] = [{
  source: "cashConverters", title: "Mirrorless camera with kit lens", price: 450,
  url: "https://example.com/items/demo-camera", imageUrl: null,
  queryType: "cashConverters", queryId: "demo-camera", foundAt: "2026-01-15T10:30:00Z",
}];
export const sampleForm: QueryFormState = {
  name: "Mirrorless camera", url: "", displayUrl: "", maxPrice: 600, minPrice: "",
  minFloat: "", maxFloat: "", requiredPhrases: "camera", requiredMatchMode: "all",
  excludePhrases: "faulty, parts", excludeMatchMode: "any", scanMode: "siteWide", dmOnly: false,
};
