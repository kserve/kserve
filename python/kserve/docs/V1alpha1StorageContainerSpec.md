# V1alpha1StorageContainerSpec

StorageContainerSpec defines a storage initializer and the URI formats it supports.
## Properties
Name | Type | Description | Notes
------------ | ------------- | ------------- | -------------
**container** | [**V1Container**](https://github.com/kubernetes-client/python/blob/master/kubernetes/docs/V1Container.md) |  | 
**pod_metadata** | [**V1alpha1StorageContainerPodMetadata**](V1alpha1StorageContainerPodMetadata.md) |  | [optional] 
**supported_uri_formats** | [**list[V1alpha1SupportedUriFormat]**](V1alpha1SupportedUriFormat.md) | List of URI formats that this container supports | 
**supports_multi_model_download** | **bool** |  | [optional] 
**workload_type** | **str** |  | [optional] 

[[Back to Model list]](../README.md#documentation-for-models) [[Back to API list]](../README.md#documentation-for-api-endpoints) [[Back to README]](../README.md)


