package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/threeport/threeport/internal/agent/notify"
)

// addEventEventHandlers adds event handlers for Event objects filtered by
// resource unique ID.
func (r *ThreeportWorkloadReconciler) addEventEventHandlers(
	ctx context.Context,
	resourceUID string,
	workloadType string,
	k8sWorkloadInstanceID uint,
	k8sWorkloadResourceInstanceID uint,
	informer cache.SharedInformer,
) {
	logger := log.FromContext(ctx)

	// add handlers for when events are added and deleted
	handlers := cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			event := obj.(*corev1.Event)
			if string(event.InvolvedObject.UID) == resourceUID {
				var eventSummary notify.EventSummary
				if k8sWorkloadResourceInstanceID != 0 {
					eventSummary = notify.EventSummary{
						EventUID:                             string(event.ObjectMeta.UID),
						WorkloadType:                         workloadType,
						KubernetesWorkloadInstanceID:         k8sWorkloadInstanceID,
						KubernetesWorkloadResourceInstanceID: k8sWorkloadResourceInstanceID,
						ObjectNamespace:                      event.InvolvedObject.Namespace,
						ObjectKind:                           event.InvolvedObject.Kind,
						ObjectName:                           event.InvolvedObject.Name,
						Timestamp:                            event.LastTimestamp,
						Type:                                 event.Type,
						Reason:                               event.Reason,
						Message:                              event.Message,
					}
				} else {
					eventSummary = notify.EventSummary{
						EventUID:                     string(event.ObjectMeta.UID),
						WorkloadType:                 workloadType,
						KubernetesWorkloadInstanceID: k8sWorkloadInstanceID,
						ObjectNamespace:              event.InvolvedObject.Namespace,
						ObjectKind:                   event.InvolvedObject.Kind,
						ObjectName:                   event.InvolvedObject.Name,
						Timestamp:                    event.LastTimestamp,
						Type:                         event.Type,
						Reason:                       event.Reason,
						Message:                      event.Message,
					}
				}
				threeportNotif := notify.ThreeportNotif{
					Event: &eventSummary,
				}
				*r.NotifChan <- threeportNotif
			}
		},
	}
	informer.AddEventHandler(handlers)
	logger.Info(
		"event handlers for resource involved events added",
		"resourceID", resourceUID,
		"kubernetesWorkloadResourceInstanceID", k8sWorkloadResourceInstanceID,
	)
}

// eventListWatch lists and watches only the events about the object with the
// given UID.  Every watched resource, pod and replicaset gets its own events
// informer, so an informer over all events in the cluster would keep a full
// copy of them per object and the agent's memory would grow with pods times
// events.
func eventListWatch(restClient cache.Getter, uid string) *cache.ListWatch {
	return cache.NewListWatchFromClient(
		restClient,
		"events",
		metav1.NamespaceAll,
		fields.OneTermEqualSelector("involvedObject.uid", uid),
	)
}
