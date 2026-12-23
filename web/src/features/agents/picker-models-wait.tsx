import { ErrorAlert } from "@/components/error-alert"
import { DetailSkeleton } from "@/components/screen-skeleton"
import { Button } from "@/components/ui/button"

// PickerModelsWait stands in for a form that names a model until usePickerModels has its models: a form saved before
// then cannot put its model under its provider, and the server refuses a bare name (issue #2874).
export function PickerModelsWait({ error, retry }: { error: unknown; retry: () => void }) {
  if (!error) return <DetailSkeleton label="Loading models" />

  return (
    <div className="flex flex-col items-start gap-2">
      <ErrorAlert error={error} />
      <Button type="button" variant="outline" size="sm" onClick={retry}>
        Try again
      </Button>
    </div>
  )
}
